package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

var (
	rejectSchema   = errors.New("invalid task schema")
	rejectBody     = errors.New("invalid task body")
	rejectProfile  = errors.New("unknown local profile")
	rejectVariant  = errors.New("command variant outside local profile")
	rejectTiming   = errors.New("task timing outside local scope")
	rejectScope    = errors.New("task outside local scope")
	rejectArtifact = errors.New("artifact reference outside local scope")
)

const maxRecentRejections = 5

func rejectionReason(err error, detailed bool) string {
	switch {
	case errors.Is(err, errDynamicStartStale):
		if detailed {
			return "STALE_DYNAMIC_START"
		}
		return "STALE_HEAD"
	case errors.Is(err, errStaleHead):
		return "STALE_HEAD"
	case errors.Is(err, errTaskExpired):
		return "EXPIRED_TASK"
	}
	if detailed {
		switch {
		case errors.Is(err, rejectSchema):
			return "INVALID_SCHEMA"
		case errors.Is(err, rejectBody):
			return "INVALID_BODY"
		case errors.Is(err, rejectProfile):
			return "UNKNOWN_PROFILE"
		case errors.Is(err, rejectVariant):
			return "INVALID_VARIANT"
		case errors.Is(err, rejectTiming):
			return "INVALID_TIMING"
		case errors.Is(err, rejectScope):
			return "OUTSIDE_SCOPE"
		case errors.Is(err, rejectArtifact):
			return "INVALID_ARTIFACT"
		}
	}
	return "INVALID_TASK"
}

func validRejectionReason(reason string) bool {
	switch reason {
	case "INVALID_TASK", "STALE_HEAD", "EXPIRED_TASK", "INVALID_SCHEMA", "INVALID_BODY",
		"UNKNOWN_PROFILE", "INVALID_VARIANT", "INVALID_TIMING", "OUTSIDE_SCOPE", "INVALID_ARTIFACT", "STALE_DYNAMIC_START":
		return true
	}
	return false
}

type statusRejection struct {
	CommentID int64  `json:"comment_id"`
	TaskID    string `json:"task_id,omitempty"`
	Reason    string `json:"reason"`
}

func recentRejections(p Policy, j *Journal) []statusRejection {
	if !p.PublishScope || len(j.Rejections) == 0 {
		return nil
	}
	ids := make([]int64, 0, len(j.Rejections))
	for id := range j.Rejections {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, k int) bool { return ids[i] > ids[k] })
	var recent []statusRejection
	for _, id := range ids[:min(len(ids), maxRecentRejections)] {
		r := j.Rejections[id]
		recent = append(recent, statusRejection{CommentID: r.CommentID, TaskID: r.TaskID, Reason: r.Reason})
	}
	return recent
}

func validRejectionProjection(s statusSnapshot) bool {
	if len(s.RecentRejections) == 0 {
		return true
	}
	if s.Scope == nil || len(s.RecentRejections) > maxRecentRejections || len(s.RecentRejections) > s.Rejected {
		return false
	}
	seen := map[string]bool{}
	for i, r := range s.RecentRejections {
		if r.CommentID <= 0 || (i > 0 && r.CommentID >= s.RecentRejections[i-1].CommentID) ||
			!validRejectionReason(r.Reason) || (r.TaskID != "" && (!idRE.MatchString(r.TaskID) || seen[r.TaskID])) {
			return false
		}
		seen[r.TaskID] = true
	}
	return true
}

func rejectionAdvice(reason, language string) string {
	switch reason {
	case "INVALID_SCHEMA":
		return tr(language, "Check required fields and types", "必須fieldと型を確認")
	case "INVALID_BODY":
		return tr(language, "Use the canonical task body", "正規task本文を使用")
	case "UNKNOWN_PROFILE", "INVALID_VARIANT":
		return tr(language, "Choose an authorized profile or variant", "認可済みprofile・選択肢を指定")
	case "INVALID_TIMING", "EXPIRED_TASK":
		return tr(language, "Check current grant and task deadlines", "grant・task期限を確認")
	case "STALE_DYNAMIC_START":
		return tr(language, "Use current exact base and a fresh work-item branch/UUID within the remaining cap", "現在のexact baseと残件数内の新規work item branch/UUIDを使用")
	case "OUTSIDE_SCOPE", "STALE_HEAD":
		return tr(language, "Recheck authorized scope and exact HEAD", "認可範囲・exact HEADを再確認")
	case "INVALID_ARTIFACT":
		return tr(language, "Check the approved published artifact reference", "認可済み公開成果物の参照を確認")
	default:
		return tr(language, "Check the task contract", "task契約を確認")
	}
}

func (s statusSnapshot) rejectionMarkdown() string {
	if len(s.RecentRejections) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(tr(s.Language, "\n**Recent admission rejections (no reservation or worker launch for these instructions)**\n\n| Instruction | Reason | Check |\n| --- | --- | --- |\n", "\n**直近の受理拒否（該当指示の予約・worker起動なし）**\n\n| 指示 | 理由 | 確認事項 |\n| --- | --- | --- |\n"))
	for _, r := range s.RecentRejections {
		fmt.Fprintf(&b, "| [#%d](https://github.com/%s/issues/%d#issuecomment-%d) | `%s` | %s |\n", r.CommentID, s.Repo, s.Issue, r.CommentID, r.Reason, rejectionAdvice(r.Reason, s.Language))
	}
	b.WriteString(tr(s.Language, "\nDo not edit or reuse a rejected instruction. Only if the supervisor is healthy and the corrected task remains authorized, submit a new comment with a fresh task UUID. Otherwise request the required owner decision.\n", "\n拒否された指示の編集・再利用は禁止。Supervisorが正常で、修正後も認可範囲内の場合に限り、新規commentと新規task UUIDで提出する。それ以外は必要なOwner判断を求める。\n"))
	return b.String()
}

func scanRejectionProjection(parent context.Context, p Policy, s statusSnapshot) error {
	if !validRejectionProjection(s) {
		return scanUninspectable
	}
	data, err := json.Marshal(s.RecentRejections)
	if err != nil {
		return scanUninspectable
	}
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	return scanInputs(ctx, p.scannerPath(), [][]byte{data, []byte(s.rejectionMarkdown())})
}
