package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/lidessen/crabbro/internal/claudecfg"
	"github.com/lidessen/crabbro/internal/daemonctl"
	"github.com/lidessen/crabbro/internal/gatewayview"
	"github.com/lidessen/crabbro/pkg/api"
	"github.com/lidessen/crabbro/pkg/client"
)

// connState is how the app last saw the daemon.
type connState int

const (
	connConnecting connState = iota
	connConnected
	connDown
)

// refreshMsg asks the sync goroutine for new data. Query carries the search
// box's text, which only the view thread reads.
type refreshMsg struct {
	query string
}

// listRefreshDebounce folds a burst of events into one list refetch.
const listRefreshDebounce = 150 * time.Millisecond

// trajKeep is how many trajectory steps the feed keeps in memory.
const trajKeep = 400

// store is the state the view reads. The sync goroutine writes it under mu;
// the frame function reads it under mu. Neither holds it across a network
// call, and slices are replaced, never edited in place.
type store struct {
	conn            connState
	connErr         string
	status          api.DaemonStatus
	requests        []api.RequestSummary // newest first
	listHiddenCount int
	listScopeActive bool
	detail          *api.RequestDetailResponse
	detailID        string
	detailErr       string
	traceReqs       []api.RequestSummary // every exchange, oldest first, for the trace
	traceReqsFetch  gwFetch
	rules           []api.Rule
	rulesFetch      gwFetch
	offloadRules    []gatewayview.OffloadRule
	scope           api.ScopeState
	hasScope        bool
	session         *api.Session
	traj            []api.Activity // newest first
	mitm            api.MITMStatusResponse
	// mitmKnown is false while the daemon has no MITM to report on: one
	// started without its flags answers 404 for the status.
	mitmKnown      bool
	claudeCfg      claudecfg.Status
	claudeCfgKnown bool
	history        api.HistoryStatus
	lastEvent      int64

	gwStatus      api.GatewayStatusResponse
	gwStatusFetch gwFetch
	gwPlans       []api.GatewayPlanStatus
	gwPlansFetch  gwFetch

	// A reset refresh supersedes plan answers from earlier background rounds.
	gwPlansRevision uint64

	gwRoutes      []api.GatewayRouteStatus
	gwRoutesFetch gwFetch
	gwUsage       api.GatewayUsageResponse
	gwUsageFetch  gwFetch
	// gwUsageAsked is the range the kept usage answer was requested with,
	// "" before any answer. The view reads the selected range itself; the
	// two together say whether these numbers cover that range.
	gwUsageAsked     string
	gwUsageCompleted uint64 // selection revision of the latest completed attempt
	gwSecrets        []api.SecretSummary
	gwSecretsFetch   gwFetch
}

// app is the state of the Crabbro window: the client of the daemon, the
// store its goroutine keeps fresh, and the view's own state.
type app struct {
	c   *client.Client
	ctx context.Context

	daemonMu       sync.Mutex
	daemonStopping bool

	mu     sync.Mutex
	st     store
	queue  []func()
	sv     ui.Services
	hasSV  bool
	traySV ui.Services

	// refresh asks the sync goroutine for a new snapshot; the query of the
	// search box rides along. It holds one pending ask at a time.
	refresh chan refreshMsg
	// refreshTimer folds event bursts before they ask.
	refreshPending bool

	// View state, read and written only on the main thread.
	page               string
	search             string
	searchSeen         string
	searchSent         string
	searchAt           time.Time
	showHidden         bool
	reqState           ui.ListState
	reqSel             int
	reqShownID         string
	pendingRequestID   string
	detailTab          int
	ruleState          ui.ListState
	ruleSel            int
	ruleShownID        string
	ruleEditMode       int // 0 overview, 1 code
	scriptDraft        string
	section            int // the daemon pane's segmented choice
	sessionName        string
	reqKindIdx         int // 0: all, 1: proxy, 2: gateway
	gwSection          gatewaySection
	gwFocusedPlan      string
	claudeSubscription claudeSubscriptionState
	gwExpandedRoute    string
	gwSelectedUsage    string
	gwUsageRevision    uint64
	gwUsageWinIdx      int // 0: 1h, 1: 24h, 2: 7d
	gwSecretName        string
	gwSecretVal         string
	gwEditPlanID        string
	gwEditPlanDesc      string
	gwEditPlanKind      string
	gwEditPlanCycle     string
	gwEditPlanAllowance string
	gwEditPlanExpires   string
	gwEditPlanErr       string
	gwQuotaResetting bool

	// mirror* are the view thread's search, hidden switch and page as of the
	// last frame, under mu: the sync goroutine reads these, never the fields
	// the widgets write.
	mirrorSearch      string
	mirrorHidden      bool
	mirrorPage        string
	mirrorKind        string
	mirrorUsage       gwUsageRequest
	trajAt            time.Time
	notes             []string
	busy              string // what an action is doing, shown in the status bar
	win               *mygo.Window
	tray              *mygo.Tray
	trayPanel         *mygo.Window
	trayDaemonSocket  string
	trayStopPending   bool
	trayQuitRequested bool
	pal               *palette // the frame's look, set as each frame begins
}

var hoverFade = ui.ElementTransition{Colors: true, Duration: 150 * time.Millisecond}

func newApp(c *client.Client, ctx context.Context) *app {
	a := &app{
		c:             c,
		ctx:           ctx,
		page:          pageTrajectory,
		gwUsageWinIdx: 1,
		mirrorUsage:   gwUsageRequest{window: "24h"},
	}
	a.refresh = make(chan refreshMsg, 1)
	return a
}

// snapshotState copies what the frame draws. Slices keep their backing
// arrays, which the sync goroutine replaces rather than edits.
func (a *app) snapshotState() store {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.st
}

// post runs fn on the main thread before its next frame. Safe from any
// goroutine.
func (a *app) post(fn func()) {
	a.mu.Lock()
	a.queue = append(a.queue, fn)
	a.mu.Unlock()
	a.invalidate()
}

// drainQueue runs what was posted since the last frame. Main thread only.
func (a *app) drainQueue() {
	for {
		a.mu.Lock()
		q := a.queue
		a.queue = nil
		a.mu.Unlock()
		if len(q) == 0 {
			return
		}
		for _, fn := range q {
			fn()
		}
	}
}

// mirrorView copies the view thread's own state where the sync goroutine
// can read it under the lock. Called once a frame.
func (a *app) mirrorView() {
	a.mu.Lock()
	a.mirrorSearch, a.mirrorHidden, a.mirrorPage = a.search, a.showHidden, a.page
	a.mirrorKind = kindForIndex(a.reqKindIdx)
	a.mirrorUsage = gwUsageRequest{window: windowForIndex(a.gwUsageWinIdx), revision: a.gwUsageRevision}
	a.mu.Unlock()
}

func (a *app) setServices(sv ui.Services) {
	a.mu.Lock()
	a.sv, a.hasSV = sv, true
	a.mu.Unlock()
}

// invalidate draws a new frame. Safe from any goroutine.
func (a *app) invalidate() {
	a.mu.Lock()
	sv, traySV := a.sv, a.traySV
	a.mu.Unlock()
	sv.Invalidate()
	traySV.Invalidate()
}

// note queues a message for the next frame's toast.
func (a *app) note(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	a.post(func() {
		a.notes = append(a.notes, msg)
		a.invalidate()
	})
}

// run keeps the store fresh until the process ends: ensure the daemon,
// take a snapshot, follow the event stream, and start over when the
// stream drops. It is the only writer of the store outside the view's
// own queue.
func (a *app) run(ctx context.Context) {
	// The window starts the daemon when it opens, once. After that a daemon
	// that went away stays away until the person starts it (the button, or
	// crabbro daemon start): respawning it here would undo a deliberate
	// crabbro daemon stop.
	first := true
	for ctx.Err() == nil {
		a.setConn(connConnecting, "")
		if first {
			first = false
			if err := a.ensureDaemon(ctx); err != nil {
				a.setConn(connDown, err.Error())
				if !sleepCtx(ctx, 3*time.Second) {
					return
				}
				continue
			}
		}
		if err := a.snapshot(ctx, ""); err != nil {
			a.setConn(connDown, err.Error())
			if !sleepCtx(ctx, 2*time.Second) {
				return
			}
			continue
		}
		a.setConn(connConnected, "")
		events, err := a.c.Subscribe(ctx, client.EventFilter{})
		if err != nil {
			a.setConn(connDown, err.Error())
			if !sleepCtx(ctx, 2*time.Second) {
				return
			}
			continue
		}
		a.follow(ctx, events)
	}
}

func (a *app) ensureDaemon(ctx context.Context) error {
	a.daemonMu.Lock()
	defer a.daemonMu.Unlock()
	if a.daemonStopping {
		return nil
	}
	return a.c.EnsureDaemon(ctx)
}

// setConn records how the daemon is and draws the change.
func (a *app) setConn(state connState, errStr string) {
	a.mu.Lock()
	a.st.conn = state
	a.st.connErr = errStr
	a.mu.Unlock()
	a.invalidate()
}

// snapshot fills the store from the list endpoints. It is the pattern the
// UI API doc prescribes: take what the screen shows, then follow events.
func (a *app) snapshot(ctx context.Context, query string) error {
	status, err := a.c.Status(ctx)
	if err != nil {
		return err
	}
	sess, _ := a.c.CurrentSession(ctx)
	scope, hasScope, _ := a.scopeIfNeeded(ctx, a.currentPage(), sess)
	if query == "" {
		query = currentQuery(a)
	}
	list := client.RequestQuery{Limit: requestListLimit, All: a.showHiddenNow(), Kind: a.currentKind()}
	reqs, reqErr := a.c.SearchRequests(ctx, query, list)
	traceReqs, traceErr := a.traceRequests(ctx, query, reqs, reqErr, list)
	rules, rulesErr := a.c.ListRules(ctx)
	offloads := gatewayview.DescribeOffloadRules(rules)
	mitm, mitmErr := a.c.CAStatus(ctx)
	hist, _ := a.c.History(ctx)
	traj, _ := a.c.Activity(ctx, "", "", trajFetch)
	gateway := a.fetchGateway(ctx, a.currentUsageRequest())
	var claudeCfg claudecfg.Status
	claudeCfgKnown := err == nil && status.ProxyAddr != ""
	if claudeCfgKnown {
		claudeCfg = claudecfg.InspectDefault(status.ProxyAddr)
	}

	a.mu.Lock()
	a.st.claudeCfg, a.st.claudeCfgKnown = claudeCfg, claudeCfgKnown
	a.st.status = status
	a.st.connErr = ""
	// Requests come oldest first; the table shows the newest at the top.
	a.st.requests = reverseRequests(reqs.Requests)
	a.st.listHiddenCount = reqs.HiddenCount
	a.st.listScopeActive = reqs.ScopeActive
	a.st.applyOffloadInputs(rules, offloads, rulesErr, traceReqs, traceErr)
	a.st.scope = scope
	a.st.hasScope = hasScope
	a.st.session = sess
	a.st.mitm, a.st.mitmKnown = mitm, mitmErr == nil
	a.st.history = hist
	a.st.traj = reverseActivity(traj.Items)
	a.st.applyGateway(gateway)
	a.mu.Unlock()
	a.invalidate()
	return nil
}

// follow applies events as they come, refetching on request changes, and
// returns when the stream drops or the context ends.
func (a *app) follow(ctx context.Context, events <-chan api.Event) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	ticks := 0
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				a.setConn(connDown, "event stream dropped")
				return
			}
			a.applyEvent(ev)
		case <-a.refresh:
			a.refreshNow(ctx)
		case <-ticker.C:
			// Events drive the lists; the tick is the safety net, and the
			// uptime on the daemon page. Off that page it runs every third.
			ticks++
			pg := a.currentPage()
			if pg == pageDaemon || pg == pageGateway || pg == pageOffload || pg == pageSettings || ticks%3 == 0 {
				a.refreshNow(ctx)
			}
		case <-ctx.Done():
			return
		}
	}
}

// refreshNow refetches the light state: the list, the rules, the session,
// and the daemon status. The trajectory only grows by events and the
// snapshot; the detail follows its own request id.
func (a *app) refreshNow(ctx context.Context) error {
	a.mu.Lock()
	query, page, usageRequest := a.mirrorSearch, a.mirrorPage, a.mirrorUsage
	list := client.RequestQuery{Limit: requestListLimit, All: a.mirrorHidden, Kind: a.mirrorKind}
	a.mu.Unlock()
	if usageRequest.window == "" {
		usageRequest.window = windowForIndex(1)
	}

	var (
		status         api.DaemonStatus
		reqs           api.ListRequestsResponse
		rules          []api.Rule
		sess           *api.Session
		scope          api.ScopeState
		hasScope       bool
		traceReqs      []api.RequestSummary
		gateway        gwAnswers
		claudeCfg      claudecfg.Status
		claudeCfgKnown bool
		err            error
		reqErr         error
		rulesErr       error
		sessErr        error
		scopeErr       error
		mitmErr        error
		traceErr       error
		detailErr      error
	)
	var requests sync.WaitGroup
	requests.Go(func() {
		status, err = a.c.Status(ctx)
		claudeCfgKnown = err == nil && status.ProxyAddr != ""
		if claudeCfgKnown {
			claudeCfg = claudecfg.InspectDefault(status.ProxyAddr)
		}
	})
	traceUsesTable := query == "" && list.All && list.Kind == ""
	requests.Go(func() {
		reqs, reqErr = a.c.SearchRequests(ctx, query, list)
		if traceUsesTable {
			traceReqs, traceErr = a.traceRequests(ctx, query, reqs, reqErr, list)
		}
	})
	if !traceUsesTable {
		requests.Go(func() {
			traceReqs, traceErr = a.listTraceRequests(ctx)
		})
	}
	requests.Go(func() { rules, rulesErr = a.c.ListRules(ctx) })
	requests.Go(func() {
		sess, sessErr = a.c.CurrentSession(ctx)
		// Fetch scope only when on the daemon page or an active session is open.
		scope, hasScope, scopeErr = a.scopeIfNeeded(ctx, page, sess)
	})
	var mitm api.MITMStatusResponse
	requests.Go(func() { mitm, mitmErr = a.c.CAStatus(ctx) })
	requests.Go(func() { gateway = a.fetchGateway(ctx, usageRequest) })
	requests.Go(func() { detailErr = a.refreshDetail(ctx) })
	requests.Wait()
	offloads := gatewayview.DescribeOffloadRules(rules)

	a.mu.Lock()
	if err == nil {
		a.st.claudeCfg, a.st.claudeCfgKnown = claudeCfg, claudeCfgKnown
		a.st.status = status
		a.st.connErr = ""
	}
	if reqErr == nil {
		a.st.requests = reverseRequests(reqs.Requests)
		a.st.listHiddenCount = reqs.HiddenCount
		a.st.listScopeActive = reqs.ScopeActive
	}
	a.st.applyOffloadInputs(rules, offloads, rulesErr, traceReqs, traceErr)
	if sessErr == nil {
		a.st.session = sess
	}
	if scopeErr == nil && (page == pageDaemon || sessErr == nil) {
		a.st.scope, a.st.hasScope = scope, hasScope
	}
	a.st.mitmKnown = mitmErr == nil
	if mitmErr == nil {
		a.st.mitm = mitm
	}
	a.st.applyGateway(gateway)
	a.mu.Unlock()

	a.invalidate()
	return errors.Join(
		refreshFailure("daemon status", err),
		refreshFailure("requests", reqErr),
		refreshFailure("rules", rulesErr),
		refreshFailure("session", sessErr),
		refreshFailure("scope", scopeErr),
		refreshFailure("MITM status", mitmErr),
		refreshFailure("trace requests", traceErr),
		refreshFailure("request detail", detailErr),
		gateway.err,
	)
}

func refreshFailure(endpoint string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", endpoint, err)
}

// applyEvent applies one event to the store, per the UI API doc: request
// events refetch their row, scope events replace the scope snapshot, and
// activity events append to the timeline.
func (a *app) applyEvent(ev api.Event) {
	if ev.ID > 0 {
		a.mu.Lock()
		a.st.lastEvent = ev.ID
		a.mu.Unlock()
	}
	switch ev.Type {
	case api.EventScopeChanged:
		var sc api.ScopeState
		if payloadJSON(ev.Payload, &sc) {
			a.mu.Lock()
			a.st.scope = sc
			a.st.hasScope = true
			a.mu.Unlock()
		}
		a.nudgeLater()
	case api.EventActivity:
		var act api.Activity
		if payloadJSON(ev.Payload, &act) {
			a.mu.Lock()
			if !hasActivity(a.st.traj, act.ID) {
				a.st.traj = append([]api.Activity{act}, a.st.traj...)
				if len(a.st.traj) > trajKeep {
					a.st.traj = a.st.traj[:trajKeep]
				}
			}
			a.mu.Unlock()
		}
		a.invalidate()
	case api.EventMITMEnabled, api.EventMITMDisabled:
		a.nudge("")
	case api.EventGatewayConfigChanged, api.EventGatewayPlanHealthChanged:
		a.nudgeLater()
	default:
		// request_started … request_failed, rule_evaluated, rule_applied:
		// the list shows the row, the detail shows the exchange.
		if ev.RequestID != "" && a.currentDetailID() == string(ev.RequestID) {
			go a.refreshDetail(a.ctx)
		}
		a.nudgeLater()
	}
}

func (a *app) actStartDaemon() {
	a.setBusy("starting daemon")
	go func() {
		err := a.ensureDaemon(a.ctx)
		a.post(func() {
			a.setBusy("")
			if err != nil {
				a.note("daemon: %v", err)
			}
			a.nudge("")
		})
	}()
}

func (a *app) actRestartDaemon() {
	a.setBusy("restarting daemon")
	go func() {
		a.daemonMu.Lock()
		var err error
		if a.trayDaemonSocket == "" {
			err = fmt.Errorf("daemon socket is unavailable")
		} else if a.daemonStopping {
			err = fmt.Errorf("daemon is stopping")
		} else {
			_, err = daemonctl.Stop(a.trayDaemonSocket, func() (int, error) {
				ctx, cancel := context.WithTimeout(a.ctx, 500*time.Millisecond)
				defer cancel()
				status, err := a.c.Status(ctx)
				return status.PID, err
			})
			if err == nil {
				err = a.c.EnsureDaemon(a.ctx)
			}
		}
		a.daemonMu.Unlock()
		if err == nil {
			a.refreshNow(a.ctx)
		}
		a.post(func() {
			a.setBusy("")
			if err != nil {
				a.note("daemon restart: %v", err)
			} else {
				a.note("daemon restarted")
			}
			a.nudge("")
		})
	}()
}

func (a *app) setBusy(what string) {
	a.mu.Lock()
	a.busy = what
	a.mu.Unlock()
	a.invalidate()
}

// askQuestion shows the native dialog with OK first, Cancel second.
func (a *app) askQuestion(message, detail string) (bool, error) {
	res, err := mygo.Dialog.Message(mygo.MessageOptions{
		Parent:  a.win,
		Type:    mygo.MessageQuestion,
		Message: message,
		Detail:  detail,
		Buttons: []string{"Delete", "Cancel"},
	})
	return err == nil && res.Button == 0, err
}
