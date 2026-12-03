package review

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// ListReviewSessionIDs indexes root metadata once per checkout and batch. Exporting complete
// transcripts for each historical session is expensive on a large database.
func ListReviewSessionIDs(ctx context.Context, tool, dir string) (map[string][]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, tool, "session", "list", "--format", "json", "--max-count", "2147483647")
	cmd.Dir = dir
	setupProcessGroup(cmd)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("list OpenCode sessions: %w", err)
	}
	var sessions []sessionMetadata
	// OpenCode 1.x emits no output when this project has no sessions.
	if len(bytes.TrimSpace(out)) > 0 {
		if err := json.Unmarshal(out, &sessions); err != nil || sessions == nil {
			return nil, errors.New("invalid OpenCode session list")
		}
	}
	ids := make(map[string][]string)
	checkouts := make(map[string]bool)
	for _, session := range sessions {
		reviewID, ok := strings.CutPrefix(session.Title, reviewTitlePrefix)
		if !ok || reviewID == "" || session.ParentID != "" {
			continue
		}
		// A reset appends "-ctx_" followed by the store-generated hex ID.
		if base, suffix, reset := strings.Cut(reviewID, "-ctx_"); reset {
			if _, err := hex.DecodeString(suffix); err != nil || suffix == "" {
				continue
			}
			reviewID = base
		}
		if session.ID == "" || strings.HasPrefix(session.ID, "-") {
			return nil, errors.New("invalid OpenCode session ID in list")
		}
		directory := session.Directory
		if directory == "" {
			directory = session.Location.Directory
		}
		match, seen := checkouts[directory]
		if !seen {
			match = sameSessionDirectory(directory, dir)
			checkouts[directory] = match
		}
		if match {
			ids[reviewID] = append(ids[reviewID], session.ID)
		}
	}
	return ids, nil
}

func DeleteSession(ctx context.Context, tool, dir, sessionID string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, tool, "session", "delete", sessionID)
	cmd.Dir = dir
	setupProcessGroup(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("delete OpenCode session %s: %w: %.512s", sessionID, err, strings.TrimSpace(StripANSI(string(out))))
	}
	return nil
}
