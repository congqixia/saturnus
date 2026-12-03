package report

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"saturnus/internal/store"
)

// Service periodically discovers chiron events and notifies the resolved
// recipients, persisting watermarks and dedup keys so nothing is missed or
// re-sent.
type Service struct {
	st     *store.Store
	sender Sender
	cfg    Config
	// collectorFactory is overridable in tests to avoid running chiron.
	collectorFactory func(name string, item Item, bin string) (Collector, error)

	mu sync.Mutex
}

// New returns a Service. sender may be nil when Lark is not configured.
func New(st *store.Store, sender Sender, cfg Config) *Service {
	return &Service{
		st:               st,
		sender:           sender,
		cfg:              cfg,
		collectorFactory: NewCollector,
	}
}

// Enabled reports whether the module master switch is on.
func (s *Service) Enabled() bool { return s != nil && s.cfg.Enabled }

// Start runs scheduled passes until ctx is cancelled or the module is
// disabled. Passes never overlap: each pass waits for the previous one before
// arming the timer. With no items configured the pass is a no-op.
func (s *Service) Start(parent context.Context) func() {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if !s.Enabled() || s.cfg.Interval <= 0 {
			return
		}
		for ctx.Err() == nil {
			if _, err := s.RunOnce(ctx, nil); err != nil && ctx.Err() == nil {
				log.Printf("report: scheduled pass failed: %v", err)
			}
			timer := time.NewTimer(s.cfg.Interval)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}()
	return func() { cancel(); <-done }
}

// PassResult summarizes one run for the caller and /sat reply.
type PassResult struct {
	Items      int `json:"items"`
	Collected  int `json:"collected"`
	Sent       int `json:"sent"`
	Recipients int `json:"recipients"`
}

// RunOnce executes one pass: for every configured collector, every item of
// that collector (filtered to itemIDs when non-empty) is collected, deduped,
// and notified.
func (s *Service) RunOnce(ctx context.Context, itemIDs []string) (PassResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.Enabled() {
		return PassResult{}, nil
	}
	var res PassResult
	for _, name := range s.cfg.Collectors {
		items, err := s.itemsFor(name, itemIDs)
		if err != nil {
			return res, err
		}
		for _, item := range items {
			if err := s.runItemCollector(ctx, item, name, &res); err != nil {
				return res, err
			}
		}
	}
	return res, nil
}

// itemsFor loads the store items for one collector, resolving each item's Ops
// credentials, and filters to the requested subset (empty = all).
func (s *Service) itemsFor(collector string, want []string) ([]Item, error) {
	stored, err := s.st.ReportItemsForCollector(collector)
	if err != nil {
		return nil, err
	}
	var out []Item
	for _, it := range stored {
		if len(want) > 0 {
			matched := false
			for _, id := range want {
				if id == it.ItemID {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		out = append(out, Item{ID: it.ItemID, Ops: s.cfg.ResolveOps(it)})
	}
	return out, nil
}

// PreviewItem collects one (collector, item) over an explicit window without
// touching watermarks or dedup state and without notifying recipients — a
// read-only inspection to verify a window's events and iterate on the report
// rendering before the scheduler sends anything. The returned text is the
// rendered report (empty when the window has no events).
func (s *Service) PreviewItem(ctx context.Context, collector, itemID string, since, until time.Time) (events []Event, text string, err error) {
	items, err := s.itemsFor(collector, []string{itemID})
	if err != nil {
		return nil, "", err
	}
	if len(items) == 0 {
		return nil, "", fmt.Errorf("no stored item %s/%s", collector, itemID)
	}
	item := items[0]
	if item.Ops.Token == "" {
		return nil, "", fmt.Errorf("item %s/%s: no Ops token resolves (set item ops_token_env/ops_token, SATURNUS_REPORT_OPS_TOKEN, or CHIRON_OPS_TOKEN)", collector, itemID)
	}
	col, err := s.collectorFactory(collector, item, s.cfg.ChironBin)
	if err != nil {
		return nil, "", err
	}
	collectCtx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	events, err = col.Collect(collectCtx, since, until)
	if err != nil {
		return nil, "", err
	}
	skip, err := s.skippedActions(collector)
	if err != nil {
		return nil, "", err
	}
	events = dropSkipped(events, skip)
	if len(events) == 0 {
		return nil, "", nil
	}
	return events, renderReport(events), nil
}

// skippedActions loads the command-configured skip actions for a collector as
// a set (exact match against Event.Action).
func (s *Service) skippedActions(collector string) (map[string]bool, error) {
	skips, err := s.st.ReportSkips(collector)
	if err != nil {
		return nil, err
	}
	set := make(map[string]bool, len(skips))
	for _, sk := range skips {
		set[sk.Action] = true
	}
	return set, nil
}

// dropSkipped removes events whose action is in skip (exact match); with an
// empty skip set the input slice is returned unchanged.
func dropSkipped(events []Event, skip map[string]bool) []Event {
	if len(skip) == 0 {
		return events
	}
	out := make([]Event, 0, len(events))
	for _, e := range events {
		if skip[e.Action] {
			continue
		}
		out = append(out, e)
	}
	return out
}

// runItemCollector handles one (item, collector) pair: watermark, collect,
// dedup, notify, then advance.
func (s *Service) runItemCollector(ctx context.Context, item Item, name string, res *PassResult) error {
	now := time.Now().UTC()
	if item.Ops.Token == "" {
		// No way to authenticate this item's collection; skip loudly instead
		// of failing the whole pass so one misconfigured item cannot block
		// the others.
		log.Printf("report: item=%s collector=%s: no Ops token resolves, skipping (set item ops_token_env/ops_token, SATURNUS_REPORT_OPS_TOKEN, or CHIRON_OPS_TOKEN)", item.ID, name)
		return nil
	}
	since, err := s.st.ReportWatermark(item.ID, name)
	if err != nil {
		return err
	}
	if since.IsZero() {
		since = now.Add(-s.cfg.Interval)
		if !s.cfg.BackfillOnStart {
			// First run: only record the watermark so a fresh server does not
			// flood recipients with historical events.
			return s.st.SetReportWatermark(item.ID, name, since)
		}
	}
	until := now

	col, err := s.collectorFactory(name, item, s.cfg.ChironBin)
	if err != nil {
		return err
	}
	collectCtx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	events, err := col.Collect(collectCtx, since, until)
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Keep the watermark; the next tick retries the same window.
		log.Printf("report: collect item=%s collector=%s: %v", item.ID, name, err)
		return nil
	}
	skip, err := s.skippedActions(name)
	if err != nil {
		return err
	}
	if n := len(events); n > 0 {
		events = dropSkipped(events, skip)
		if dropped := n - len(events); dropped > 0 {
			log.Printf("report: item=%s collector=%s: skipped %d event(s) by action skip rules", item.ID, name, dropped)
		}
	}

	var fresh []Event
	for _, e := range events {
		ok, err := s.st.ReportEventSent(e.DedupKey())
		if err != nil {
			return err
		}
		if !ok {
			fresh = append(fresh, e)
		}
	}
	res.Collected += len(fresh)
	if len(fresh) == 0 {
		return s.st.SetReportWatermark(item.ID, name, until)
	}

	text := renderReport(fresh)
	targets, err := s.recipients(item.ID)
	if err != nil {
		return err
	}
	deliverable := len(targets) > 0 && s.sender != nil && s.sender.Enabled()
	switch {
	case s.cfg.DryRun:
		log.Printf("report: dry-run item=%s collector=%s events=%d recipients=%d\n%s", item.ID, name, len(fresh), len(targets), text)
		res.Recipients += len(targets)
	case !deliverable:
		// No recipient can receive it (Lark disabled or no targets): treat the
		// events as handled so a later-enabled sender does not flood old
		// events.
		log.Printf("report: item=%s collector=%s events=%d but no deliverable recipients (Lark disabled or no targets)", item.ID, name, len(fresh))
	default:
		sent := 0
		for _, t := range targets {
			if t.ID == "" {
				continue
			}
			if err := s.sender.SendText(t.Type, t.ID, text); err != nil {
				log.Printf("report: send to %s %s failed: %v", t.Type, t.ID, err)
				continue
			}
			sent++
		}
		if sent == 0 {
			// All sends failed: do not advance the watermark or dedup, so the
			// window is retried on the next tick.
			log.Printf("report: item=%s collector=%s events=%d all sends failed", item.ID, name, len(fresh))
			return nil
		}
		res.Recipients += sent
	}

	keys := make([]string, 0, len(fresh))
	for _, e := range fresh {
		keys = append(keys, e.DedupKey())
	}
	if err := s.st.MarkReportEventsSent(keys, now); err != nil {
		return err
	}
	if err := s.st.SetReportWatermark(item.ID, name, until); err != nil {
		return err
	}
	res.Items++
	res.Sent += len(fresh)
	return nil
}

// SupportsCollector reports whether name is one of the configured collectors
// (used to validate /sat report item add).
func (s *Service) SupportsCollector(name string) bool {
	for _, c := range s.cfg.Collectors {
		if c == name {
			return true
		}
	}
	return false
}

// ItemViews lists the stored items with their credentials resolved for
// display (the literal token is never exposed).
func (s *Service) ItemViews() []ItemView {
	items, err := s.st.ReportItems()
	if err != nil {
		return nil
	}
	var out []ItemView
	for _, it := range items {
		ops := s.cfg.ResolveOps(it)
		out = append(out, ItemView{
			Collector:   it.Collector,
			ItemID:      it.ItemID,
			OpsTokenEnv: it.OpsTokenEnv,
			HasOpsToken: it.OpsToken != "",
			OpsBase:     it.OpsBase,
			TokenOK:     ops.Token != "",
			AddedBy:     it.AddedBy,
			CreatedAt:   it.CreatedAt,
		})
	}
	return out
}

// ItemView is the sanitized representation of a stored item: the literal Ops
// token is never exposed (HasOpsToken only records whether one is stored).
type ItemView struct {
	Collector   string    `json:"collector"`
	ItemID      string    `json:"item_id"`
	OpsTokenEnv string    `json:"ops_token_env,omitempty"`
	HasOpsToken bool      `json:"has_ops_token"`
	OpsBase     string    `json:"ops_base,omitempty"`
	TokenOK     bool      `json:"token_ok"` // a token resolves (per-item or fallback)
	AddedBy     string    `json:"added_by"`
	CreatedAt   time.Time `json:"created_at"`
}

// ItemRecipients is the resolved notification list for one item.
type ItemRecipients struct {
	ItemID     string      `json:"item_id"`
	Recipients []Recipient `json:"recipients"`
}

// Status describes the module for /sat report status and the HTTP API.
type Status struct {
	Enabled    bool                    `json:"enabled"`
	Interval   string                  `json:"interval"`
	Collectors []string                `json:"collectors"`
	Items      []ItemView              `json:"items"`
	Recipients []store.ReportRecipient `json:"recipients"`
	Resolved   []ItemRecipients        `json:"resolved"`
	Skips      []store.ReportSkip      `json:"skips"`
	Watermarks []store.ItemWatermark   `json:"watermarks"`
}

// Status renders the current module state. store read failures are skipped;
// the caller logs them if it cares.
func (s *Service) Status() Status {
	st := Status{
		Enabled:    s.Enabled(),
		Interval:   s.cfg.Interval.String(),
		Collectors: append([]string(nil), s.cfg.Collectors...),
	}
	st.Items = s.ItemViews()
	if recipients, err := s.st.ReportRecipients(); err == nil {
		st.Recipients = recipients
	}
	if skips, err := s.st.ReportSkipsAll(); err == nil {
		st.Skips = skips
	}
	if items, err := s.st.ReportItems(); err == nil {
		seen := map[string]bool{}
		for _, it := range items {
			if seen[it.ItemID] {
				continue
			}
			seen[it.ItemID] = true
			recs, err := s.recipients(it.ItemID)
			if err != nil {
				continue
			}
			st.Resolved = append(st.Resolved, ItemRecipients{ItemID: it.ItemID, Recipients: recs})
		}
	}
	if wm, err := s.st.ReportWatermarks(); err == nil {
		st.Watermarks = wm
	}
	return st
}
