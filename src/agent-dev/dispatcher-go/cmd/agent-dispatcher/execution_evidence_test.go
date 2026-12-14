package main

import "testing"

func TestExecutionEvidenceSummary(t *testing.T) {
	wall, zero, nonzero := int64(125), 0, 7
	j := &Journal{Records: map[string]Record{
		"legacy":  {State: "PUBLISHED"},
		"intent":  {State: "RESERVED", Execution: &ExecutionEvidence{}},
		"success": {State: "PUBLISHED", Execution: &ExecutionEvidence{WallMS: &wall, ExitCode: &zero}},
		"failure": {State: "PUBLISHED", Execution: &ExecutionEvidence{WallMS: &wall, ExitCode: &nonzero}},
		"timeout": {State: "UNCERTAIN", Execution: &ExecutionEvidence{WallMS: &wall}, Failure: &TaskFailure{Stage: "EXECUTE", Reason: "DEADLINE"}},
	}}
	for _, r := range j.Records {
		if !validExecutionEvidence(r) {
			t.Fatal("valid execution evidence rejected")
		}
	}
	s := summarizeExecution(j)
	if s.ReservedTasks != 5 || s.LaunchIntents != 4 || s.AdapterReturns != 3 ||
		s.ZeroExits != 1 || s.NonzeroExits != 1 || s.UnknownExitCodes != 3 ||
		s.ExecutionDeadlines != 1 || s.UnknownLaunches != 1 || s.ObservedWallMS != 375 ||
		s.Published != 3 || s.Uncertain != 2 {
		t.Fatal("inaccurate evidence summary", s)
	}
	if validExecutionEvidence(Record{State: "PUBLISHED", Execution: &ExecutionEvidence{}}) {
		t.Fatal("unreturned launch intent accepted as published")
	}
	if validExecutionEvidence(Record{State: "UNCERTAIN", Execution: &ExecutionEvidence{ExitCode: &zero}}) {
		t.Fatal("exit without observed return accepted")
	}
	if declaredStorage(Policy{}) != "unknown" || declaredStorage(Policy{StateStorage: "persistent"}) != "persistent" {
		t.Fatal("storage declaration confused with observed persistence")
	}
}
