package gh

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/akira-toriyama/cifail/internal/core"
)

// The run log archive lays logs out as follows (measured 2026-12-23 on 146 archives):
//   - "<ordinal>_<jobName>.txt"          — the whole job log
//   - "<jobName>/<stepNumber>_<step>.txt" — one file per step, only in the first hour
//     or so after the job
//   - "<jobName>/system.txt"             — runner diagnostics (ignored)
//
// After a rerun it has no file of a job that ran only in an earlier attempt, although
// the jobs of the run still list that job.
var (
	jobLogRe  = regexp.MustCompile(`^\d+_(.+)\.txt$`)
	stepLogRe = regexp.MustCompile(`^([^/]+)/(\d+)_(.+)\.txt$`)
)

// LogArchive is keyed by the job name as the archive spells it (logName).
type LogArchive struct {
	jobLogs  map[string]string
	stepLogs map[string]map[int]string // by step number
}

func (c *Client) FetchLogs(ctx context.Context, runID int64) (*LogArchive, error) {
	status, b, err := c.getRaw(ctx, c.repoPath(fmt.Sprintf("/actions/runs/%d/logs", runID)))
	if status == http.StatusGone {
		return nil, core.APIf("GitHub no longer has the logs of run %d (410 Gone)", runID)
	}
	if err != nil {
		return nil, err
	}
	return parseLogZip(b)
}

// JobLogByID fetches the whole log of one job without the archive. ok is false when
// GitHub has no log of the job.
func (c *Client) JobLogByID(ctx context.Context, jobID int64) (log string, ok bool, err error) {
	status, b, err := c.getRaw(ctx, c.repoPath(fmt.Sprintf("/actions/jobs/%d/logs", jobID)))
	if status == http.StatusNotFound || status == http.StatusGone {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return string(b), true, nil
}

func parseLogZip(b []byte) (*LogArchive, error) {
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return nil, core.APIf("the run log archive is not a valid zip (%v)", err)
	}
	a := &LogArchive{
		jobLogs:  map[string]string{},
		stepLogs: map[string]map[int]string{},
	}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		name := f.Name
		if m := stepLogRe.FindStringSubmatch(name); m != nil {
			num, convErr := strconv.Atoi(m[2])
			if convErr != nil {
				continue
			}
			content, readErr := readZipFile(f)
			if readErr != nil {
				return nil, readErr
			}
			if a.stepLogs[m[1]] == nil {
				a.stepLogs[m[1]] = map[int]string{}
			}
			a.stepLogs[m[1]][num] = content
			continue
		}
		if m := jobLogRe.FindStringSubmatch(name); m != nil {
			content, readErr := readZipFile(f)
			if readErr != nil {
				return nil, readErr
			}
			a.jobLogs[m[1]] = content
		}
	}
	return a, nil
}

func (a *LogArchive) StepLog(jobName string, stepNumber int) (string, bool) {
	s, ok := a.stepLogs[logName(jobName)][stepNumber]
	return s, ok
}

func (a *LogArchive) JobLog(jobName string) (string, bool) {
	s, ok := a.jobLogs[logName(jobName)]
	return s, ok
}

func readZipFile(f *zip.File) (string, error) {
	rc, err := f.Open()
	if err != nil {
		return "", core.APIf("open %s in log archive: %v", f.Name, err)
	}
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(rc)
	if err != nil {
		return "", core.APIf("read %s in log archive: %v", f.Name, err)
	}
	return string(b), nil
}

// logName is a job's name as the log archive spells it. Measured 2026-12-23 on 590 jobs:
// "/" becomes "_", ":", "*", "?", "<" and ">" are dropped, and a name of 98 characters
// stays whole. cli/cli's getJobNameForLogFilename, which drops "/" and cuts at 90, does
// not match these archives. Where this rule is wrong the job has no file, and the caller
// asks for its log by id; a looser match would find another job's file.
func logName(jobName string) string { return logNameReplacer.Replace(jobName) }

var logNameReplacer = strings.NewReplacer("/", "_", ":", "", "*", "", "?", "", "<", "", ">", "")
