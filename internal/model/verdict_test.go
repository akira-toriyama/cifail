package model

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestVerdictSuccessOmitsJobsAndNote(t *testing.T) {
	v := Verdict{
		SHA: "abc123", Status: "completed", Conclusion: "success", ElapsedS: 210,
		Runs:   []RunOutcome{{ID: 1, Name: "ci", Status: "completed", Conclusion: "success"}},
		Budget: Budget{LimitBytes: 8192},
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	s := string(b)
	if strings.Contains(s, `"jobs"`) {
		t.Errorf("success run must omit jobs: %s", s)
	}
	if strings.Contains(s, `"note"`) {
		t.Errorf("empty note must be omitted: %s", s)
	}
	if !strings.Contains(s, `"conclusion":"success"`) {
		t.Errorf("conclusion missing: %s", s)
	}
}

func TestVerdictFailureCarriesExcerpts(t *testing.T) {
	v := Verdict{
		SHA: "abc123", Status: "completed", Conclusion: "failure", ElapsedS: 312,
		Runs: []RunOutcome{{
			ID: 2, Name: "ci", Status: "completed", Conclusion: "failure",
			Jobs: []Job{{ID: 9, Name: "build", Conclusion: "failure",
				FailedSteps: []FailedStep{{Number: 6, Name: "go test",
					Excerpts: []Excerpt{{StartLine: 40, Reason: "match", Lines: []string{"--- FAIL"}}}}}}},
		}},
	}
	b, _ := json.Marshal(v)
	if !strings.Contains(string(b), "--- FAIL") {
		t.Errorf("excerpt lines must survive marshal: %s", b)
	}
}

// A reader of the JSON tells a run GitHub listed no unfinished job for from a run it
// was not asked about, so the empty list is printed and the nil one is not.
func TestUnfinishedJobsOfARun(t *testing.T) {
	for _, tc := range []struct {
		name string
		jobs []UnfinishedJob
		want string
	}{
		{"not asked for", nil, `{"id":7,"name":"ci","status":"in_progress","conclusion":""}`},
		{"none listed", []UnfinishedJob{}, `{"id":7,"name":"ci","status":"in_progress","conclusion":"","unfinished_jobs":[]}`},
		{"one queued", []UnfinishedJob{{ID: 9, Name: "test (macos)", Status: "queued", HTMLURL: "https://github.com/o/r/actions/runs/7/job/9"}},
			`{"id":7,"name":"ci","status":"in_progress","conclusion":"",` +
				`"unfinished_jobs":[{"id":9,"name":"test (macos)","status":"queued","html_url":"https://github.com/o/r/actions/runs/7/job/9"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, err := json.Marshal(RunOutcome{ID: 7, Name: "ci", Status: "in_progress", UnfinishedJobs: tc.jobs})
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if string(b) != tc.want {
				t.Errorf("got  %s\nwant %s", b, tc.want)
			}
		})
	}
}
