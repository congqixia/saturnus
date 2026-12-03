package report

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// ChangesReport mirrors `chiron changes -stdout` JSON output.
type ChangesReport struct {
	OrgID   string            `json:"org_id"`
	OrgName string            `json:"org_name"`
	After   time.Time         `json:"after"`
	Until   time.Time         `json:"until"`
	Changes []InstanceChanges `json:"changes"`
}

// InstanceChanges is one instance and its actions in the window.
type InstanceChanges struct {
	Instance Instance `json:"instance"`
	Actions  []Action `json:"actions"`
}

// Instance mirrors the Ops instance list item. Only display fields are kept.
type Instance struct {
	InstanceID   string `json:"instanceId"`
	InstanceName string `json:"instanceName"`
	Status       int    `json:"status"`
	RegionID     string `json:"regionId"`
	DBVersion    string `json:"dbVersion"`
	ClassID      string `json:"classId"`
	CuType       int    `json:"cuType"`
	CreateTime   string `json:"createTime"`
	LastUpdate   string `json:"lastUpdate"`
}

// Action mirrors one Ops action history row. Raw params (which can contain
// rootPwd and other secrets) are never deserialized into this struct; only the
// spec/replica deltas are surfaced.
type Action struct {
	JobID       string `json:"jobId"`
	InstanceID  string `json:"instanceId"`
	Action      string `json:"action"`
	TaskKey     string `json:"taskKey"`
	Status      int    `json:"status"`
	CreateTime  string `json:"createTime"`
	LastUpdate  string `json:"lastUpdate"`
	OldClassID  string `json:"oldClassId"`
	NewClassID  string `json:"newClassId"`
	SrcReplica  string `json:"sourceReplica"`
	Replica     string `json:"replica"`
	ProcessInst string `json:"processInstanceId"`
}

// changesCollector discovers org instance changes by invoking the chiron
// binary's `changes` subcommand.
type changesCollector struct {
	bin  string
	item Item
}

func (c *changesCollector) Name() string { return "changes" }

// maxCollectOutput bounds the decoded report size.
const maxCollectOutput = 8 << 20

// Collect runs `chiron changes -org <item> -after <since> -until <until>
// -stdout`, injecting the report-owned Ops token/base into the child process
// environment (chiron reads credentials only from env), and maps every action
// to an Event.
func (c *changesCollector) Collect(ctx context.Context, since, until time.Time) ([]Event, error) {
	args := []string{
		"changes",
		"-org", c.item.ID,
		"-after", since.UTC().Format(time.RFC3339),
		"-until", until.UTC().Format(time.RFC3339),
		"-stdout",
	}
	cmd := exec.CommandContext(ctx, c.bin, args...)
	cmd.Env = append(os.Environ(), "CHIRON_OPS_TOKEN="+c.item.Ops.Token)
	if c.item.Ops.Base != "" {
		cmd.Env = append(cmd.Env, "CHIRON_OPS_BASE="+c.item.Ops.Base)
	}
	var buf limitedBuffer
	var errBuf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("chiron changes %s: %v: %s", c.item.ID, err, strings.TrimSpace(errBuf.String()))
	}
	if buf.Len() == 0 {
		return nil, fmt.Errorf("chiron changes %s: empty report on stdout", c.item.ID)
	}
	var rep ChangesReport
	if err := json.Unmarshal(buf.Bytes(), &rep); err != nil {
		return nil, fmt.Errorf("chiron changes %s: decode report: %w", c.item.ID, err)
	}

	var events []Event
	for _, ic := range rep.Changes {
		inst := ic.Instance
		for _, a := range ic.Actions {
			t, ok := parseActionTime(a.CreateTime)
			if !ok || t.Before(since) {
				continue
			}
			events = append(events, Event{
				Source:       c.Name(),
				OrgID:        c.item.ID,
				OrgName:      rep.OrgName,
				InstanceID:   inst.InstanceID,
				InstanceName: inst.InstanceName,
				Action:       a.Action,
				Status:       a.Status,
				Time:         t,
				Change:       changeSummary(a),
			})
		}
	}
	return events, nil
}

// limitedBuffer is a stdout sink that never grows beyond maxCollectOutput.
type limitedBuffer struct {
	bytes.Buffer
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.Len() >= maxCollectOutput {
		return len(p), nil
	}
	room := maxCollectOutput - b.Len()
	if room < len(p) {
		p = p[:room]
	}
	_, _ = b.Buffer.Write(p)
	return len(p), nil
}

// parseActionTime parses the Ops API's "2006-01-02 15:04:05" timestamps.
func parseActionTime(value string) (time.Time, bool) {
	if value == "" {
		return time.Time{}, false
	}
	t, err := time.ParseInLocation("2006-01-02 15:04:05", value, time.Local)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// changeSummary renders a safe, human-readable summary of an action's spec /
// replica delta, falling back to the action name.
func changeSummary(a Action) string {
	var parts []string
	if a.OldClassID != "" && a.NewClassID != "" && a.OldClassID != a.NewClassID {
		parts = append(parts, fmt.Sprintf("class %s→%s", a.OldClassID, a.NewClassID))
	}
	if a.SrcReplica != "" && a.Replica != "" && a.SrcReplica != a.Replica {
		parts = append(parts, fmt.Sprintf("replica %s→%s", a.SrcReplica, a.Replica))
	}
	if len(parts) == 0 {
		parts = append(parts, a.Action)
	}
	return strings.Join(parts, ", ")
}
