package main

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

type reactionFake struct {
	*fakeRemote
	j     *Journal
	calls []string
	fail  bool
}

func (f *reactionFake) react(_ context.Context, id int64, content string) error {
	if id != 101 {
		return errors.New("unexpected comment")
	}
	f.calls = append(f.calls, content+":"+f.j.Records[taskID].State)
	if f.fail {
		return errors.New("reaction unavailable")
	}
	return nil
}

func TestTaskReactionLifecycle(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail bool
		want []string
	}{
		{"success", false, []string{"eyes:RESERVED", "rocket:RESERVED", "hooray:PUBLISHED"}},
		{"advisory failure", true, []string{"eyes:RESERVED", "rocket:RESERVED", "hooray:PUBLISHED"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, p, j, head := fixture(t)
			task := comment(p, head)
			ordinary := task
			ordinary.ID = 102
			ordinary.Body = "Ordinary comment"
			api := &reactionFake{fakeRemote: &fakeRemote{p: p, list: []Comment{task, ordinary}}, j: j, fail: tc.fail}
			worked, err := runCycle(context.Background(), dir, p, j, api, success)
			if err != nil || !worked || api.posts != 1 || !reflect.DeepEqual(api.calls, tc.want) {
				t.Fatalf("worked=%v err=%v posts=%d reactions=%v", worked, err, api.posts, api.calls)
			}
			worked, err = runCycle(context.Background(), dir, p, j, api, success)
			if err != nil || worked || !reflect.DeepEqual(api.calls, tc.want) {
				t.Fatalf("replay: worked=%v err=%v reactions=%v", worked, err, api.calls)
			}
		})
	}
}

func TestTaskReactionExecutionFailure(t *testing.T) {
	dir, p, j, head := fixture(t)
	api := &reactionFake{fakeRemote: &fakeRemote{p: p, list: []Comment{comment(p, head)}}, j: j}
	_, err := runCycle(context.Background(), dir, p, j, api, func(context.Context, Policy, Task) (Terminal, error) {
		return Terminal{}, errors.New("failure")
	})
	want := []string{"eyes:RESERVED", "rocket:RESERVED", "confused:UNCERTAIN"}
	if err == nil || api.posts != 0 || !reflect.DeepEqual(api.calls, want) {
		t.Fatalf("err=%v posts=%d reactions=%v", err, api.posts, api.calls)
	}
}

func TestTaskReactionNonzeroCommand(t *testing.T) {
	dir, p, j, head := fixture(t)
	api := &reactionFake{fakeRemote: &fakeRemote{p: p, list: []Comment{comment(p, head)}}, j: j}
	code := 2
	m := resultMetadata{Version: 3, Repo: p.Repo, TaskID: taskID, CommentID: 101, State: "COMPLETED",
		Outcome: "COMMAND_EXITED", ExitCode: &code}
	body, err := m.body(p.Issue, false, "")
	if err != nil {
		t.Fatal(err)
	}
	r := Record{TaskID: taskID, CommentID: 101, State: "PUBLISHED", Body: body}
	j.Records[taskID] = r
	notifyTaskFinished(context.Background(), dir, p, api, r, nil)
	if !reflect.DeepEqual(api.calls, []string{"confused:PUBLISHED"}) {
		t.Fatalf("reactions=%v", api.calls)
	}
}
