package main

import (
	"errors"
	"sort"
	"strings"
	"time"
)

func resultTask(c Comment, p Policy) (string, error) {
	if c.User.ID != p.Publisher || !strings.HasPrefix(c.Body, resultMarker) {
		return "", nil
	}
	r, err := parseResultMetadata(c.Body)
	if err != nil || r.Repo != p.Repo || !idRE.MatchString(r.TaskID) ||
		c.ID < 1 || c.IssueURL != issueURL(p) || c.Created == "" || c.Created != c.Updated {
		return "", errors.New("invalid publisher record")
	}
	return r.TaskID, nil
}

func selectTask(comments []Comment, j *Journal, p Policy, head string, now time.Time) (*Task, error) {
	return selectTaskWithHistory(comments, j, p, head, now, nil)
}

type replayHistory struct {
	tasks    map[string]bool
	comments map[int64]bool
}

func selectTaskWithHistory(comments []Comment, j *Journal, p Policy, head string, now time.Time, prior *replayHistory) (*Task, error) {
	tasks, err := selectTasksWithHistory(comments, j, p, head, now, prior)
	if err != nil || len(tasks) == 0 {
		return nil, err
	}
	return &tasks[0], nil
}

func selectTasksWithHistory(comments []Comment, j *Journal, p Policy, head string, now time.Time, prior *replayHistory) ([]Task, error) {
	known := map[int64]bool{}
	for _, r := range j.Records {
		known[r.CommentID] = true
	}
	results := map[string]bool{}
	for _, c := range comments {
		id, err := resultTask(c, p)
		if err != nil {
			return nil, err
		}
		if id != "" {
			results[id] = true
		}
	}
	if j.Rejections == nil {
		j.Rejections = map[int64]Rejection{}
	}
	ids := map[string]bool{}
	for _, r := range j.Rejections {
		if r.TaskID != "" {
			if results[r.TaskID] {
				return nil, errors.New("result for rejected task")
			}
			ids[r.TaskID] = true
		}
	}
	var candidates []Task
	for _, c := range comments {
		if r, ok := j.Rejections[c.ID]; ok {
			if digest([]byte(c.Body)) != r.BodySHA || c.User.ID != p.Author || c.Created != c.Updated || c.IssueURL != issueURL(p) {
				// Rejected comments are terminal; never treat edits as new work.
				return nil, errors.New("rejected comment changed")
			}
			continue
		}
		if c.ID <= p.After || c.User.ID != p.Author || !taskForPolicy(c, p) || known[c.ID] {
			continue
		}
		// An API/transport identity inconsistency is not an ordinary invalid task.
		if c.IssueURL != issueURL(p) || c.Created == "" || c.Created != c.Updated {
			return nil, errors.New("invalid task transport")
		}
		t, err := parseTask(c, p, head, now)
		if err == nil && t.ArtifactTaskID != "" {
			if _, sourceErr := artifactSource(p, j, t); sourceErr != nil {
				err = rejectArtifact
			}
		}
		if err == nil && dynamicBranch(p, t.Branch) && publicationTask(p, t) {
			err = checkDynamicAdmission(p, j, t)
		}
		if errors.Is(err, errStopped) {
			return nil, err
		}
		if prior != nil && (prior.comments[c.ID] || prior.tasks[t.ID]) {
			return nil, errors.New("task identity reused across grants")
		}
		if idRE.MatchString(t.ID) {
			if _, ok := j.Records[t.ID]; ok {
				return nil, errors.New("task identity reused")
			}
			if ids[t.ID] || results[t.ID] {
				return nil, errors.New("duplicate task or existing result without reservation")
			}
			ids[t.ID] = true
		}
		if err != nil {
			reason := rejectionReason(err, p.PublishScope)
			id := ""
			if idRE.MatchString(t.ID) {
				id = t.ID
			}
			j.Rejections[c.ID] = Rejection{CommentID: c.ID, TaskID: id, BodySHA: digest([]byte(c.Body)), Reason: reason}
			continue
		}
		candidates = append(candidates, t)
	}
	sort.Slice(candidates, func(i, k int) bool {
		if candidates[i].Priority != candidates[k].Priority {
			return candidates[i].Priority > candidates[k].Priority
		}
		return candidates[i].CommentID < candidates[k].CommentID
	})
	return candidates, nil
}

func matchResult(comments []Comment, r Record, p Policy) (int64, error) {
	var found int64
	for _, c := range comments {
		id, err := resultTask(c, p)
		if err != nil {
			return 0, err
		}
		if id != r.TaskID {
			continue
		}
		if c.Body != r.Body || found != 0 {
			return 0, errors.New("conflicting result")
		}
		found = c.ID
	}
	return found, nil
}

// A cap is bound to the immutable policy and durable reservations, not a
// process-local counter. An unresolved task must be reconciled before exit.
func taskLimitReached(p Policy, j *Journal) bool {
	if p.MaxTasks == 0 || len(j.Records) < p.MaxTasks {
		return false
	}
	for _, r := range j.Records {
		if r.State != "PUBLISHED" {
			return false
		}
	}
	return true
}

// Count only unseen possible task comments. The full list still goes through
// selectTask for replay, rejected comment integrity and publisher checks.
func pendingCandidates(all []Comment, j *Journal, p Policy) int {
	known := map[int64]bool{}
	for _, r := range j.Records {
		known[r.CommentID] = true
	}
	n := 0
	for _, c := range all {
		if c.ID > p.After && c.User.ID == p.Author && taskForPolicy(c, p) && !known[c.ID] {
			if _, rejected := j.Rejections[c.ID]; !rejected {
				n++
			}
		}
	}
	return n
}

// Verify retained immutable published evidence before admitting new work,
// even during an otherwise idle poll.
func verifyPublishedHistory(all []Comment, j *Journal, p Policy) error {
	tasks := map[int64]Record{}
	results := map[int64]Record{}
	for _, r := range j.Records {
		if r.State == "PUBLISHED" {
			tasks[r.CommentID] = r
			results[r.RemoteID] = r
		}
	}
	for _, c := range all {
		if r, ok := tasks[c.ID]; ok {
			if c.User.ID != p.Author || c.IssueURL != issueURL(p) ||
				c.Created == "" || c.Created != c.Updated || digest([]byte(c.Body)) != r.TaskSHA {
				return errors.New("published task evidence changed")
			}
			delete(tasks, c.ID)
		}
		if r, ok := results[c.ID]; ok {
			if c.User.ID != p.Publisher || c.IssueURL != issueURL(p) ||
				c.Created == "" || c.Created != c.Updated || c.Body != r.Body {
				return errors.New("published result evidence changed")
			}
			delete(results, c.ID)
		}
	}
	if len(tasks) != 0 || len(results) != 0 {
		return errors.New("published evidence missing")
	}
	return nil
}
