package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/rvanmech/unky-mo/internal/config"
	"github.com/rvanmech/unky-mo/internal/ops"
	"github.com/rvanmech/unky-mo/internal/pubsub"
	"github.com/rvanmech/unky-mo/internal/state"
	ttmux "github.com/rvanmech/unky-mo/internal/tmux"
	"github.com/rvanmech/unky-mo/internal/trigger"
)

// TriggerSource is one trigger's Pub/Sub subscription.
type TriggerSource interface {
	Pull(ctx context.Context, max int) ([]pubsub.Message, error)
	Ack(ctx context.Context, ackIDs []string) error
}

// Trigger is a configured [[trigger]] with its key and subscription
// (docs/plans/triggers.md).
type Trigger struct {
	Config config.TriggerConfig
	Key    []byte
	Source TriggerSource
}

// Trigger timings; tests shorten them.
var (
	triggerRetry    = 30 * time.Second // after a failed pull
	triggerReadyFor = 2 * time.Minute  // how long a new session gets to start
	triggerReadyTry = time.Second
)

// triggerPullMax is how many messages one pull asks for.
const triggerPullMax = 10

// RunTriggers pulls each trigger's subscription until ctx ends. mo web
// runs it in a goroutine when [[trigger]]s are configured.
func (s *Server) RunTriggers(ctx context.Context) {
	if s.deps.TriggerStore == nil {
		return
	}
	for i := range s.deps.Triggers {
		go s.runTrigger(ctx, &s.deps.Triggers[i])
	}
	<-ctx.Done()
}

func (s *Server) runTrigger(ctx context.Context, t *Trigger) {
	for ctx.Err() == nil {
		if err := s.triggerPull(ctx, t); err != nil && ctx.Err() == nil {
			fmt.Fprintf(os.Stderr, "trigger %s: %v\n", t.Config.Name, err)
			select {
			case <-ctx.Done():
			case <-time.After(triggerRetry):
			}
		}
	}
}

// triggerPull is one pull: each message is claimed and decided, the batch
// acknowledged, then prompts are delivered in the background (waiting for a
// new session to start would outlast the ack deadline).
func (s *Server) triggerPull(ctx context.Context, t *Trigger) error {
	msgs, err := t.Source.Pull(ctx, triggerPullMax)
	if err != nil {
		return err
	}
	var acks []string
	var deliveries []func()
	for _, m := range msgs {
		if deliver := s.handleTriggerMessage(t, m, time.Now()); deliver != nil {
			deliveries = append(deliveries, deliver)
		}
		acks = append(acks, m.AckID)
	}
	ackErr := t.Source.Ack(ctx, acks)
	for _, d := range deliveries {
		go d()
	}
	return ackErr
}

// handleTriggerMessage verifies and decides one message, records the
// outcome, and launches a session when the decision says so. It returns
// the prompt's delivery, or nil. Every message is acknowledged after this,
// whatever happened: a refused one would only be refused again.
func (s *Server) handleTriggerMessage(t *Trigger, m pubsub.Message, now time.Time) func() {
	store := s.deps.TriggerStore
	rec := trigger.Record{Trigger: t.Config.Name}
	reject := func(reason string) func() {
		rec.Action, rec.Reason = "reject", reason
		s.addTriggerRecord(rec)
		return nil
	}
	if err := trigger.Verify(t.Key, m.Data, m.Attributes, now); err != nil {
		return reject(err.Error())
	}
	ev, err := trigger.Parse(m.Data)
	if err != nil {
		return reject(err.Error())
	}
	rec.EventID, rec.Kind, rec.IncidentID, rec.Title = ev.ID, ev.Kind, ev.Incident.ID, ev.Label()

	claimed, err := store.Claim(t.Config.Name, ev.ID)
	if err != nil {
		// Without the claim on disk a redelivery could launch twice.
		return reject("couldn't record the event: " + err.Error())
	}
	if !claimed {
		return nil // a redelivery: already handled, nothing new to log
	}

	live, err := s.liveTriggerSessions(t.Config.Name)
	if err != nil {
		rec.Action, rec.Reason = "skip", "couldn't list windows: "+err.Error()
		s.addTriggerRecord(rec)
		return nil
	}
	d := trigger.Decide(ev, live, t.Config.MaxRunning)
	rec.Action, rec.Reason, rec.WindowID = d.Action, d.Reason, d.WindowID
	switch d.Action {
	case "launch":
		windowID, err := s.launchForTrigger(t.Config)
		if err != nil {
			rec.Action, rec.Reason = "skip", "launch failed: "+err.Error()
			s.addTriggerRecord(rec)
			s.pushTrigger(rec, "Couldn't investigate: "+ev.Label(), rec.Reason)
			return nil
		}
		rec.WindowID = windowID
		s.addTriggerRecord(rec)
		s.pushTrigger(rec, "Investigating: "+ev.Label(), t.Config.Project+" · "+ev.Incident.Component)
		prompt := trigger.Prompt(t.Config.Prompt, ev)
		return func() { s.deliverTriggerPrompt(windowID, ev.ID, prompt, true) }
	case "forward":
		s.addTriggerRecord(rec)
		text := trigger.FollowUp(ev)
		return func() { s.deliverTriggerPrompt(d.WindowID, ev.ID, text, false) }
	default:
		s.addTriggerRecord(rec)
		if ev.Kind == trigger.KindOpened {
			s.pushTrigger(rec, "Not investigating: "+ev.Label(), d.Reason)
		}
		return nil
	}
}

func (s *Server) addTriggerRecord(rec trigger.Record) {
	if _, err := s.deps.TriggerStore.Add(rec); err != nil {
		fmt.Fprintf(os.Stderr, "trigger %s: log: %v\n", rec.Trigger, err)
	}
}

// liveTriggerSessions is the trigger's launched sessions whose window is
// still open (a session's window closes when its agent exits).
func (s *Server) liveTriggerSessions(name string) ([]trigger.Session, error) {
	windows, err := s.deps.Sessions.ListWindows()
	if err != nil {
		return nil, err
	}
	open := map[string]bool{}
	for _, w := range windows {
		open[w.ID] = true
	}
	var live []trigger.Session
	for _, sess := range s.deps.TriggerStore.Launched(name) {
		if open[sess.WindowID] {
			live = append(live, sess)
		}
	}
	return live, nil
}

// launchForTrigger starts a session on the project's main checkout with the
// trigger's agent and permission mode: the primary window when nothing runs
// there, else a sibling. It never moves the tmux client.
func (s *Server) launchForTrigger(t config.TriggerConfig) (string, error) {
	path, ok := s.findProjectPath(t.Project)
	if !ok {
		return "", fmt.Errorf("project %q not found", t.Project)
	}
	agent := s.defaultAgent()
	if t.Agent != "" {
		agent = s.agentByKey(t.Agent)
	}
	if agent == nil {
		return "", fmt.Errorf("unknown agent %q", t.Agent)
	}
	branches, err := s.deps.Worktrees.ListBranches(path)
	if err != nil {
		return "", err
	}
	cwd := ""
	for _, b := range branches {
		if b.IsMain {
			cwd = checkoutPath(path, b)
			break
		}
	}
	if cwd == "" {
		return "", fmt.Errorf("%s has no main checkout", t.Project)
	}
	shellCmd := ops.AgentShellCmd(agent, "") + t.PermissionFlag()

	s.launchMu.Lock()
	defer s.launchMu.Unlock()
	primaryName := ttmux.ComposeWindowName(t.Project, "", "")
	var res *ops.LaunchResult
	if len(liveRowsAt(s.readState(), cwd)) == 0 && !s.deps.Sessions.WindowExists(primaryName) {
		res, err = s.deps.Sessions.Launch(ops.LaunchParams{
			WindowName:    primaryName,
			Cwd:           cwd,
			ShellCmd:      shellCmd,
			AgentKey:      agent.Key,
			AttachSidebar: true,
		})
	} else {
		res, err = s.deps.Sessions.LaunchSibling(ops.SiblingParams{
			ProjectName: t.Project,
			Cwd:         cwd,
			ShellCmd:    shellCmd,
			AgentKey:    agent.Key,
			NoSwitch:    true,
		})
	}
	if err != nil {
		return "", err
	}
	id := windowIDFromTarget(res.Target)
	if !windowIDPattern.MatchString(id) {
		return "", fmt.Errorf("launched, but got no window id from %q", res.Target)
	}
	return id, nil
}

var errNotReady = errors.New("not ready")

// deliverTriggerPrompt waits for the window's session to accept a message,
// then pastes text into it, with the composer's checks. fresh is a session
// that was just launched: it must reach idle; a running one may also be
// working or on a question (Claude Code queues what's typed mid-turn).
func (s *Server) deliverTriggerPrompt(windowID, eventID, text string, fresh bool) {
	deadline := time.Now().Add(triggerReadyFor)
	var err error
	for {
		if err = s.tryTriggerPrompt(windowID, text, fresh); !errors.Is(err, errNotReady) && !errors.Is(err, errInputBoxBusy) {
			break
		}
		if time.Now().After(deadline) {
			err = fmt.Errorf("the session wasn't ready to take the prompt within %s", triggerReadyFor)
			break
		}
		time.Sleep(triggerReadyTry)
	}
	failure := ""
	if err != nil {
		failure = "prompt not sent: " + err.Error()
		fmt.Fprintf(os.Stderr, "trigger prompt for %s: %v\n", windowID, err)
	}
	if err := s.deps.TriggerStore.MarkPrompted(windowID, eventID, failure); err != nil {
		fmt.Fprintf(os.Stderr, "trigger log: %v\n", err)
	}
}

func (s *Server) tryTriggerPrompt(windowID, text string, fresh bool) error {
	_, _, status, ok := s.resolveSession(windowID)
	if !ok {
		return errNotReady // no session yet (starting, or on the trust dialog)
	}
	switch status {
	case state.StatusIdle:
	case state.StatusActive, state.StatusQuestion:
		if fresh {
			return errNotReady
		}
	default:
		return errNotReady
	}
	defer s.paneLock(windowID)()
	if err := s.checkInputBoxEmpty(s.claudeTarget(windowID)); err != nil {
		if errors.Is(err, errInputBoxBusy) {
			return err
		}
		return errNotReady // a dialog may be up; look again
	}
	return s.deps.Prompts.SendPastedText(s.claudeTarget(windowID), text)
}

// pushTrigger tells the devices that take "needs input" about a trigger.
func (s *Server) pushTrigger(rec trigger.Record, title, body string) {
	if s.deps.Push == nil {
		return
	}
	msg := PushMessage{Kind: "trigger", Title: clip(title, 120), Body: clip(body, maxNotifyBody), Tag: "mo-trigger-" + rec.IncidentID}
	if rec.WindowID != "" {
		msg.URL, msg.Window = "/chat?window="+url.QueryEscape(rec.WindowID), rec.WindowID
	}
	for _, e := range s.deps.Push.Entries() {
		if !e.Events.Input {
			continue
		}
		go func(e PushEntry) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if err := s.deps.Push.Deliver(ctx, e, msg); err != nil {
				fmt.Fprintf(os.Stderr, "push to %s: %v\n", deviceName(e), err)
			}
		}(e)
	}
}

// handleTriggers lists recent trigger events, newest first.
func (s *Server) handleTriggers(w http.ResponseWriter, r *http.Request) {
	out := struct {
		Triggers []string         `json:"triggers"`
		Log      []trigger.Record `json:"log"`
	}{Triggers: []string{}, Log: []trigger.Record{}}
	for _, t := range s.deps.Triggers {
		out.Triggers = append(out.Triggers, t.Config.Name)
	}
	if s.deps.TriggerStore != nil {
		out.Log = s.deps.TriggerStore.Log()
	}
	writeJSON(w, out)
}
