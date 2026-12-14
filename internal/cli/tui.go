package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/spf13/cobra"

	"github.com/dineshanjana/devpeek/internal/api"
	"github.com/dineshanjana/devpeek/internal/backend"
	"github.com/dineshanjana/devpeek/internal/client"
	"github.com/dineshanjana/devpeek/internal/endpoints"
	"github.com/dineshanjana/devpeek/internal/model"
	"github.com/dineshanjana/devpeek/internal/replay"
)

func tuiCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "tui",
		Aliases: []string{"ui"},
		Short:   "Interactive terminal UI: live requests, errors, endpoints and details",
		Long: `A full-screen view of everything Devpeek captures.

  1 2 3 / tab   requests · errors · endpoints
  ↑ ↓ j k       move          enter   details
  /             search        esc     close / clear search
  f             fetch/XHR only, or everything
  t             cycle browser tabs
  space         pause or follow new requests
  c             copy as curl (in details)
  x             clear captured requests
  q             quit`,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := mustClient()
			if err != nil {
				return err
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			m := newTUI(ctx, &apiSource{c: c})
			_, err = tea.NewProgram(m, tea.WithContext(ctx)).Run()
			if err == tea.ErrProgramKilled {
				return nil
			}
			return err
		},
	}
}

// ---- data source (the daemon; faked in tests) ----

type tuiSource interface {
	Requests(ctx context.Context) ([]api.RequestSummary, error)
	Tabs(ctx context.Context) ([]model.Tab, error)
	Endpoints(ctx context.Context) ([]endpoints.Endpoint, error)
	Detail(ctx context.Context, id uint64) (*api.DetailResponse, error)
	Status(ctx context.Context) (api.StatusResponse, error)
	Reset(ctx context.Context) error
	// Stream delivers events until ctx ends or the connection drops.
	Stream(ctx context.Context, fn func(event string, data []byte)) error
}

type apiSource struct{ c *client.Client }

func (s *apiSource) Requests(ctx context.Context) ([]api.RequestSummary, error) {
	var res api.ListResponse[api.RequestSummary]
	err := s.c.Get(ctx, "/v1/requests", url.Values{"limit": {"2000"}, "backend": {"true"}}, &res)
	return res.Items, err
}

func (s *apiSource) Tabs(ctx context.Context) ([]model.Tab, error) {
	var res api.ListResponse[model.Tab]
	err := s.c.Get(ctx, "/v1/tabs", nil, &res)
	return res.Items, err
}

func (s *apiSource) Endpoints(ctx context.Context) ([]endpoints.Endpoint, error) {
	var res api.EndpointsResponse
	err := s.c.Get(ctx, "/v1/endpoints", nil, &res)
	return res.Items, err
}

func (s *apiSource) Detail(ctx context.Context, id uint64) (*api.DetailResponse, error) {
	var d api.DetailResponse
	err := s.c.Get(ctx, "/v1/requests/"+strconv.FormatUint(id, 10), url.Values{"max_body": {"65536"}}, &d)
	return &d, err
}

func (s *apiSource) Status(ctx context.Context) (api.StatusResponse, error) {
	var st api.StatusResponse
	err := s.c.Get(ctx, "/v1/status", nil, &st)
	return st, err
}

func (s *apiSource) Reset(ctx context.Context) error {
	return s.c.Post(ctx, "/v1/reset", map[string]string{}, nil)
}

func (s *apiSource) Stream(ctx context.Context, fn func(string, []byte)) error {
	// backend=true: each request waits (briefly) for its server and DB time.
	resp, err := s.c.Raw(ctx, "/v1/stream", url.Values{"backend": {"true"}, "wait": {"1s"}})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return readSSE(ctx, resp.Body, fn)
}

// ---- messages ----

type (
	tuiLoadedMsg struct {
		reqs []api.RequestSummary
		err  error
	}
	tuiTabsMsg      []model.Tab
	tuiStatusMsg    api.StatusResponse
	tuiEndpointsMsg struct {
		items []endpoints.Endpoint
		err   error
	}
	tuiDetailMsg struct {
		id  uint64
		d   *api.DetailResponse
		err error
	}
	tuiStreamMsg struct {
		event string
		data  []byte
	}
	tuiStreamDownMsg struct{ err error }
	tuiReconnectMsg  struct{}
	tuiTickMsg       time.Time
	tuiResetMsg      struct{ err error }
	tuiFlashMsg      string
)

const (
	viewRequests = iota
	viewErrors
	viewEndpoints
)

const tuiMaxRequests = 5000

type tuiModel struct {
	ctx    context.Context
	src    tuiSource
	events chan tuiStreamMsg

	width, height int

	view int
	reqs []api.RequestSummary // ascending by ID
	// hasBackend: some request has server timing, so the SERVER and DB
	// columns are worth their space.
	hasBackend bool
	index      map[uint64]int
	eps        []endpoints.Endpoint
	tabs       []model.Tab
	tabFilter  string // "" = all tabs
	apiOnly    bool
	search     string
	searching  bool
	follow     bool
	cursor     int // row in the visible list
	offset     int // first visible row

	detail       *api.DetailResponse
	detailLines  []string
	detailScroll int
	detailID     uint64

	status       api.StatusResponse
	live         bool
	flash        string
	flashUntil   time.Time
	confirmReset bool
	err          string
}

func newTUI(ctx context.Context, src tuiSource) *tuiModel {
	return &tuiModel{ctx: ctx, src: src, events: make(chan tuiStreamMsg, 512), index: map[uint64]int{}, follow: true, width: 100, height: 30}
}

func (m *tuiModel) Init() tea.Cmd {
	return tea.Batch(m.loadCmd(), m.tabsCmd(), m.statusCmd(), m.streamCmd(), m.waitEvent(), tuiTick())
}

func tuiTick() tea.Cmd {
	return tea.Tick(2*time.Second, func(t time.Time) tea.Msg { return tuiTickMsg(t) })
}

func (m *tuiModel) loadCmd() tea.Cmd {
	return func() tea.Msg {
		reqs, err := m.src.Requests(m.ctx)
		return tuiLoadedMsg{reqs: reqs, err: err}
	}
}

func (m *tuiModel) tabsCmd() tea.Cmd {
	return func() tea.Msg {
		tabs, err := m.src.Tabs(m.ctx)
		if err != nil {
			return nil
		}
		return tuiTabsMsg(tabs)
	}
}

func (m *tuiModel) statusCmd() tea.Cmd {
	return func() tea.Msg {
		st, err := m.src.Status(m.ctx)
		if err != nil {
			return nil
		}
		return tuiStatusMsg(st)
	}
}

func (m *tuiModel) endpointsCmd() tea.Cmd {
	return func() tea.Msg {
		eps, err := m.src.Endpoints(m.ctx)
		return tuiEndpointsMsg{items: eps, err: err}
	}
}

func (m *tuiModel) detailCmd(id uint64) tea.Cmd {
	return func() tea.Msg {
		d, err := m.src.Detail(m.ctx, id)
		return tuiDetailMsg{id: id, d: d, err: err}
	}
}

// streamCmd runs the SSE reader; events go through m.events so Update stays
// single-threaded.
func (m *tuiModel) streamCmd() tea.Cmd {
	return func() tea.Msg {
		err := m.src.Stream(m.ctx, func(event string, data []byte) {
			select {
			case m.events <- tuiStreamMsg{event: event, data: append([]byte(nil), data...)}:
			case <-m.ctx.Done():
			}
		})
		return tuiStreamDownMsg{err: err}
	}
}

func (m *tuiModel) waitEvent() tea.Cmd {
	return func() tea.Msg {
		select {
		case ev := <-m.events:
			return ev
		case <-m.ctx.Done():
			return nil
		}
	}
}

func (m *tuiModel) setFlash(s string) {
	m.flash, m.flashUntil = s, time.Now().Add(3*time.Second)
}

// ---- update ----

func (m *tuiModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.renderDetail()
		m.clamp()
	case tuiLoadedMsg:
		if msg.err != nil {
			m.err = msg.err.Error()
			return m, nil
		}
		m.err = ""
		m.reqs, m.index = nil, map[uint64]int{}
		sort.Slice(msg.reqs, func(i, j int) bool { return msg.reqs[i].ID < msg.reqs[j].ID })
		for _, r := range msg.reqs {
			m.upsert(r)
		}
		m.live = true
		if m.follow {
			m.cursor = m.rows() - 1
		}
		m.clamp()
	case tuiTabsMsg:
		m.tabs = msg
	case tuiStatusMsg:
		m.status = api.StatusResponse(msg)
	case tuiEndpointsMsg:
		if msg.err == nil {
			m.eps = msg.items
			m.clamp()
		}
	case tuiDetailMsg:
		if msg.id != m.detailID {
			return m, nil
		}
		if msg.err != nil {
			m.setFlash("details: " + msg.err.Error())
			m.detailID = 0
			return m, nil
		}
		m.detail = msg.d
		m.detailScroll = 0
		m.renderDetail()
	case tuiStreamMsg:
		m.handleEvent(msg)
		return m, m.waitEvent()
	case tuiStreamDownMsg:
		if m.ctx.Err() != nil {
			return m, nil
		}
		m.live = false
		return m, tea.Tick(2*time.Second, func(time.Time) tea.Msg { return tuiReconnectMsg{} })
	case tuiReconnectMsg:
		// Reload everything: events may have been missed while disconnected.
		return m, tea.Batch(m.loadCmd(), m.streamCmd())
	case tuiTickMsg:
		cmds := []tea.Cmd{tuiTick(), m.tabsCmd(), m.statusCmd()}
		if m.view == viewEndpoints {
			cmds = append(cmds, m.endpointsCmd())
		}
		return m, tea.Batch(cmds...)
	case tuiResetMsg:
		if msg.err != nil {
			m.setFlash("clear failed: " + msg.err.Error())
		} else {
			m.setFlash("cleared")
		}
	case tuiFlashMsg:
		m.setFlash(string(msg))
	case tea.KeyPressMsg:
		return m.key(msg)
	case tea.MouseWheelMsg:
		if msg.Button == tea.MouseWheelUp {
			m.move(-3)
		} else if msg.Button == tea.MouseWheelDown {
			m.move(3)
		}
	}
	return m, nil
}

func (m *tuiModel) handleEvent(ev tuiStreamMsg) {
	switch ev.event {
	case "request":
		var r api.RequestSummary
		if json.Unmarshal(ev.data, &r) == nil {
			m.upsert(r)
			if m.follow {
				m.cursor = len(m.visible()) - 1
			}
			m.clamp()
		}
	case "reset":
		m.reqs, m.index, m.eps = nil, map[uint64]int{}, nil
		m.cursor, m.offset = 0, 0
		m.closeDetail()
	case "lagged":
		m.setFlash("some live events were dropped; press r to reload")
	}
}

func (m *tuiModel) upsert(r api.RequestSummary) {
	if r.Backend.HasServer() {
		m.hasBackend = true
	}
	if i, ok := m.index[r.ID]; ok {
		m.reqs[i] = r
		return
	}
	if n := len(m.reqs); n > 0 && r.ID < m.reqs[n-1].ID {
		// Out of order (rare): insert sorted and rebuild the index.
		i := sort.Search(n, func(i int) bool { return m.reqs[i].ID > r.ID })
		m.reqs = append(m.reqs, api.RequestSummary{})
		copy(m.reqs[i+1:], m.reqs[i:])
		m.reqs[i] = r
		m.reindex()
	} else {
		m.reqs = append(m.reqs, r)
		m.index[r.ID] = len(m.reqs) - 1
	}
	if len(m.reqs) > tuiMaxRequests {
		m.reqs = append([]api.RequestSummary(nil), m.reqs[len(m.reqs)-tuiMaxRequests:]...)
		m.reindex()
	}
}

func (m *tuiModel) reindex() {
	m.index = make(map[uint64]int, len(m.reqs))
	for i, r := range m.reqs {
		m.index[r.ID] = i
	}
}

func (m *tuiModel) key(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	s := k.String()
	if s == "ctrl+c" {
		return m, tea.Quit
	}
	if m.searching {
		switch s {
		case "enter":
			m.searching = false
		case "esc":
			m.searching, m.search = false, ""
		case "backspace":
			if r := []rune(m.search); len(r) > 0 {
				m.search = string(r[:len(r)-1])
			}
		default:
			if k.Text != "" {
				m.search += k.Text
			}
		}
		m.cursor, m.offset = 0, 0
		m.follow = false
		m.clamp()
		return m, nil
	}
	if m.confirmReset {
		m.confirmReset = false
		if s == "y" {
			return m, func() tea.Msg { return tuiResetMsg{err: m.src.Reset(m.ctx)} }
		}
		m.setFlash("not cleared")
		return m, nil
	}
	if m.detail != nil || m.detailID != 0 {
		return m.detailKey(s)
	}
	switch s {
	case "q":
		return m, tea.Quit
	case "1":
		m.setView(viewRequests)
	case "2":
		m.setView(viewErrors)
	case "3":
		m.setView(viewEndpoints)
		return m, m.endpointsCmd()
	case "tab":
		m.setView((m.view + 1) % 3)
		if m.view == viewEndpoints {
			return m, m.endpointsCmd()
		}
	case "shift+tab":
		m.setView((m.view + 2) % 3)
		if m.view == viewEndpoints {
			return m, m.endpointsCmd()
		}
	case "up", "k":
		m.move(-1)
	case "down", "j":
		m.move(1)
	case "pgup", "ctrl+u":
		m.move(-m.bodyHeight())
	case "pgdown", "ctrl+d":
		m.move(m.bodyHeight())
	case "home", "g":
		m.follow = false
		m.cursor = 0
		m.clamp()
	case "end", "G":
		m.cursor = m.rows() - 1
		m.follow = m.view != viewEndpoints
		m.clamp()
	case "space", "p":
		m.follow = !m.follow
		if m.follow {
			m.cursor = m.rows() - 1
			m.clamp()
		}
	case "/":
		m.searching = true
	case "esc":
		m.search = ""
		m.clamp()
	case "f":
		m.apiOnly = !m.apiOnly
		m.cursor = m.rows() - 1
		m.clamp()
	case "t":
		m.cycleTab()
	case "r":
		return m, tea.Batch(m.loadCmd(), m.endpointsCmd())
	case "x":
		m.confirmReset = true
	case "enter":
		id := m.selectedID()
		if id != 0 {
			m.detailID = id
			m.detail, m.detailLines = nil, nil
			return m, m.detailCmd(id)
		}
	}
	return m, nil
}

func (m *tuiModel) detailKey(s string) (tea.Model, tea.Cmd) {
	page := max(1, m.height-4)
	switch s {
	case "q":
		return m, tea.Quit
	case "esc", "enter", "backspace":
		m.closeDetail()
	case "up", "k":
		m.detailScroll--
	case "down", "j":
		m.detailScroll++
	case "pgup", "ctrl+u":
		m.detailScroll -= page
	case "pgdown", "ctrl+d", "space":
		m.detailScroll += page
	case "home", "g":
		m.detailScroll = 0
	case "end", "G":
		m.detailScroll = len(m.detailLines)
	case "c":
		if m.detail == nil {
			return m, nil
		}
		spec, err := replay.FromRequest(m.detail.Item)
		if err != nil {
			m.setFlash("can't build curl: " + err.Error())
			return m, nil
		}
		curl, err := replay.Curl(spec, defaultShell())
		if err != nil {
			m.setFlash("can't build curl: " + err.Error())
			return m, nil
		}
		m.setFlash("copied curl command (secrets stay redacted; use `devpeek curl " + strconv.FormatUint(m.detail.Item.ID, 10) + " --reveal` for real values)")
		return m, tea.SetClipboard(curl)
	case "[", "left", "h":
		return m.stepDetail(-1)
	case "]", "right", "l":
		return m.stepDetail(1)
	}
	m.detailScroll = max(0, min(m.detailScroll, len(m.detailLines)-1))
	return m, nil
}

// stepDetail moves to the previous/next request while details are open.
func (m *tuiModel) stepDetail(d int) (tea.Model, tea.Cmd) {
	if m.view == viewEndpoints {
		return m, nil
	}
	m.move(d)
	id := m.selectedID()
	if id == 0 || id == m.detailID {
		return m, nil
	}
	m.detailID = id
	return m, m.detailCmd(id)
}

func (m *tuiModel) closeDetail() {
	m.detail, m.detailLines, m.detailID, m.detailScroll = nil, nil, 0, 0
}

func (m *tuiModel) setView(v int) {
	if v == m.view {
		return
	}
	m.view = v
	m.cursor, m.offset = 0, 0
	m.follow = v != viewEndpoints
	if m.follow {
		m.cursor = m.rows() - 1
	}
	m.clamp()
}

func (m *tuiModel) cycleTab() {
	var ids []string
	for _, t := range m.tabs {
		if t.Type == "page" && t.State != "closed" {
			ids = append(ids, t.ID)
		}
	}
	if len(ids) == 0 {
		m.tabFilter = ""
		m.setFlash("no other tabs")
		return
	}
	next := ""
	if m.tabFilter == "" {
		next = ids[0]
	} else {
		for i, id := range ids {
			if id == m.tabFilter && i+1 < len(ids) {
				next = ids[i+1]
			}
		}
	}
	m.tabFilter = next
	m.cursor = m.rows() - 1
	m.clamp()
}

func (m *tuiModel) move(d int) {
	if m.detail != nil && d != 1 && d != -1 {
		m.detailScroll = max(0, m.detailScroll+d)
		return
	}
	m.cursor += d
	m.follow = m.view != viewEndpoints && m.cursor >= m.rows()-1
	m.clamp()
}

// ---- filtering ----

var apiTypes = map[string]bool{"fetch": true, "xhr": true, "websocket": true, "eventsource": true}

func (m *tuiModel) visible() []int {
	out := make([]int, 0, len(m.reqs))
	q := strings.ToLower(m.search)
	for i := range m.reqs {
		r := &m.reqs[i]
		if m.view == viewErrors && !(r.State == model.StateFailed || r.Status >= 400) {
			continue
		}
		if m.tabFilter != "" && r.TabID != m.tabFilter {
			continue
		}
		if m.apiOnly && !apiTypes[strings.ToLower(r.Type)] && r.Kind != model.KindServerAction {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(r.Method+" "+r.URL+" "+strconv.Itoa(r.Status)+" "+r.Action+" "+r.Error), q) {
			continue
		}
		out = append(out, i)
	}
	return out
}

func (m *tuiModel) visibleEndpoints() []endpoints.Endpoint {
	if m.search == "" {
		return m.eps
	}
	q := strings.ToLower(m.search)
	var out []endpoints.Endpoint
	for _, e := range m.eps {
		if strings.Contains(strings.ToLower(e.Method+" "+e.Host+e.Pattern+" "+e.Action), q) {
			out = append(out, e)
		}
	}
	return out
}

func (m *tuiModel) rows() int {
	if m.view == viewEndpoints {
		return len(m.visibleEndpoints())
	}
	return len(m.visible())
}

func (m *tuiModel) selectedID() uint64 {
	if m.view == viewEndpoints {
		eps := m.visibleEndpoints()
		if m.cursor >= 0 && m.cursor < len(eps) {
			return eps[m.cursor].LastID
		}
		return 0
	}
	vis := m.visible()
	if m.cursor >= 0 && m.cursor < len(vis) {
		return m.reqs[vis[m.cursor]].ID
	}
	return 0
}

func (m *tuiModel) bodyHeight() int { return max(1, m.height-4) }

func (m *tuiModel) clamp() {
	n := m.rows()
	m.cursor = max(0, min(m.cursor, n-1))
	h := m.bodyHeight()
	if m.cursor < m.offset {
		m.offset = m.cursor
	}
	if m.cursor >= m.offset+h {
		m.offset = m.cursor - h + 1
	}
	m.offset = max(0, min(m.offset, max(0, n-h)))
}

// ---- view ----

var (
	tuiTitle    = lipgloss.NewStyle().Bold(true)
	tuiActive   = lipgloss.NewStyle().Bold(true).Reverse(true)
	tuiSelected = lipgloss.NewStyle().Reverse(true)
	tuiDim      = lipgloss.NewStyle().Faint(true)
	tuiWarn     = lipgloss.NewStyle().Foreground(lipgloss.Color("3"))
	tuiErr      = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	tuiOK       = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
)

func (m *tuiModel) View() tea.View {
	v := tea.NewView(m.render())
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	v.WindowTitle = "devpeek"
	return v
}

func (m *tuiModel) render() string {
	var b strings.Builder
	b.WriteString(m.header())
	b.WriteString("\n")
	if m.detailID != 0 {
		b.WriteString(m.renderDetailView())
	} else if m.err != "" {
		b.WriteString(tuiErr.Render("  " + m.err))
		b.WriteString(strings.Repeat("\n", max(0, m.height-3)))
	} else if m.view == viewEndpoints {
		b.WriteString(m.renderEndpoints())
	} else {
		b.WriteString(m.renderRequests())
	}
	b.WriteString(m.footer())
	return b.String()
}

func (m *tuiModel) header() string {
	tabs := []string{"1 Requests", "2 Errors", "3 Endpoints"}
	var parts []string
	for i, t := range tabs {
		label := " " + t + " "
		if i == viewErrors {
			if n := m.errorCount(); n > 0 {
				label = " " + t + " (" + strconv.Itoa(n) + ") "
			}
		}
		if i == m.view {
			parts = append(parts, tuiActive.Render(label))
		} else {
			parts = append(parts, label)
		}
	}
	left := tuiTitle.Render("devpeek") + "  " + strings.Join(parts, " ")
	var info []string
	if m.tabFilter != "" {
		info = append(info, "tab: "+m.tabLabel(m.tabFilter))
	}
	if m.apiOnly {
		info = append(info, "fetch/XHR only")
	}
	if m.search != "" || m.searching {
		info = append(info, "search: "+m.search)
	}
	switch {
	case !m.live:
		info = append(info, tuiErr.Render("● offline"))
	case m.status.Browser.State == "disconnected":
		info = append(info, tuiWarn.Render("● browser closed"))
	case m.follow && m.view != viewEndpoints:
		info = append(info, tuiOK.Render("● live"))
	default:
		info = append(info, tuiWarn.Render("❚❚ paused"))
	}
	right := strings.Join(info, "  ")
	gap := m.width - lipgloss.Width(left) - lipgloss.Width(right)
	if gap < 1 {
		return ansi.Truncate(left+"  "+right, m.width, "…")
	}
	return left + strings.Repeat(" ", gap) + right
}

func (m *tuiModel) tabLabel(id string) string {
	for _, t := range m.tabs {
		if t.ID == id {
			title := t.Title
			if title == "" {
				title = t.URL
			}
			return ansi.Truncate(title, 30, "…")
		}
	}
	return shortID(id)
}

func (m *tuiModel) errorCount() int {
	n := 0
	for i := range m.reqs {
		if m.reqs[i].State == model.StateFailed || m.reqs[i].Status >= 400 {
			n++
		}
	}
	return n
}

func (m *tuiModel) footer() string {
	var s string
	switch {
	case m.confirmReset:
		s = tuiWarn.Render("Clear all captured requests? y = yes, any other key = no")
	case m.searching:
		s = "/" + m.search + "▏" + tuiDim.Render("   enter: keep · esc: clear")
	case m.flash != "" && time.Now().Before(m.flashUntil):
		s = m.flash
	case m.detailID != 0:
		s = tuiDim.Render("↑↓ scroll · ←→ prev/next request · c copy as curl · esc back · q quit")
	default:
		s = tuiDim.Render("↑↓ move · enter details · / search · f fetch/XHR · t tab · space pause · x clear · q quit")
	}
	return "\n" + ansi.Truncate(s, m.width, "…")
}

func (m *tuiModel) renderRequests() string {
	h := m.bodyHeight()
	vis := m.visible()
	var b strings.Builder
	cols := m.width - 2
	head := "     ID  TIME      METHOD  STATUS     DUR  TYPE        URL"
	if m.hasBackend {
		head = "     ID  TIME      METHOD  STATUS     DUR   SERVER  DB         TYPE        URL"
	}
	b.WriteString(tuiDim.Render(fit(head, cols)))
	b.WriteString("\n")
	if len(vis) == 0 {
		msg := "  waiting for requests… use your app in the Devpeek browser"
		if m.view == viewErrors {
			msg = "  no failed requests"
		} else if m.search != "" || m.apiOnly || m.tabFilter != "" {
			msg = "  nothing matches the current filters (esc clears search, f toggles fetch/XHR, t switches tab)"
		}
		b.WriteString(tuiDim.Render(msg))
		b.WriteString(strings.Repeat("\n", h-1))
		return b.String()
	}
	end := min(len(vis), m.offset+h-1)
	lines := 0
	for row := m.offset; row < end; row++ {
		r := m.reqs[vis[row]]
		status := tuiStatus(r)
		typ := r.Type
		if r.Kind != "" {
			typ = r.Kind
		}
		target := strings.TrimPrefix(strings.TrimPrefix(r.URL, "http://"), "https://")
		if r.Action != "" {
			target += " → " + r.Action + "()"
		}
		if r.Error != "" && r.Status == 0 {
			target += "  " + r.Error
		}
		urlW := max(10, cols-56)
		prefix := fmt.Sprintf("%7s  %s  %-6s  ", "#"+strconv.FormatUint(r.ID, 10), r.Time.Local().Format("15:04:05"), fit(r.Method, 6))
		backendCols := ""
		if m.hasBackend {
			urlW = max(10, cols-76)
			backendCols = "  " + tuiBackendCols(r.Backend)
		}
		rest := fmt.Sprintf("  %7s%s  %-10s  %s", fmtDuration(r.DurationMs), backendCols, fit(strings.ToLower(typ), 10), truncMiddle(target, urlW))
		if row == m.cursor {
			b.WriteString(tuiSelected.Render(fit(prefix+fmt.Sprintf("%-6s", status)+rest, cols)))
		} else {
			b.WriteString(prefix + tuiStatusStyle(r).Render(fmt.Sprintf("%-6s", status)) + rest)
		}
		b.WriteString("\n")
		lines++
	}
	b.WriteString(strings.Repeat("\n", max(0, h-1-lines)))
	return b.String()
}

// tuiBackendCols renders the SERVER and DB columns (18 cells): server time,
// then database time and query count, or "—" when the backend sent nothing.
func tuiBackendCols(b *backend.Summary) string {
	server, db := "—", "—"
	if b.HasServer() {
		server = fmtMs(*b.ServerMs)
		if b.DBMs != nil {
			db = fmtMs(*b.DBMs) + "·" + strconv.Itoa(b.Queries) + "q"
		}
		if b.Repeated != nil {
			db += "!" // repeated query (N+1); details in the request view
		}
	}
	return pad(server, 7, true) + "  " + fit(db, 9)
}

func tuiStatus(r api.RequestSummary) string {
	switch {
	case r.State == model.StateFailed:
		switch {
		case strings.Contains(r.Error, "CORS"):
			return "CORS"
		case strings.Contains(r.Error, "ERR_ABORTED") || strings.Contains(r.Error, "canceled") || strings.Contains(r.Error, "tab closed"):
			return "CANCEL"
		}
		return "ERR"
	case r.Status == 0:
		return "…"
	}
	return strconv.Itoa(r.Status)
}

func tuiStatusStyle(r api.RequestSummary) lipgloss.Style {
	switch {
	case r.State == model.StateFailed || r.Status >= 500:
		return tuiErr
	case r.Status >= 400:
		return tuiWarn
	case r.Status >= 300:
		return tuiDim
	case r.Status > 0:
		return tuiOK
	}
	return tuiDim
}

func (m *tuiModel) renderEndpoints() string {
	h := m.bodyHeight()
	eps := m.visibleEndpoints()
	cols := m.width - 2
	var b strings.Builder
	b.WriteString(tuiDim.Render(fit("METHOD  CALLS  ERRORS     AVG     P95  LAST  ENDPOINT", cols)))
	b.WriteString("\n")
	if len(eps) == 0 {
		b.WriteString(tuiDim.Render("  no API endpoints yet"))
		b.WriteString(strings.Repeat("\n", h-1))
		return b.String()
	}
	end := min(len(eps), m.offset+h-1)
	lines := 0
	for row := m.offset; row < end; row++ {
		e := eps[row]
		name := e.Host + e.Pattern
		if e.Kind == model.KindServerAction {
			name = "action " + e.Action
			if e.Action == "" {
				name = "action " + e.ActionID
			}
		}
		errs := strconv.Itoa(e.Errors)
		line := fmt.Sprintf("%-6s  %5d  %6s  %6s  %6s  %4s  %s", fit(e.Method, 6), e.Calls, errs,
			fmtDuration(e.AvgMs), fmtDuration(e.P95Ms), lastStatus(e.LastStatus), truncMiddle(name, max(10, cols-48)))
		switch {
		case row == m.cursor:
			line = tuiSelected.Render(fit(line, cols))
		case e.Errors > 0:
			line = tuiWarn.Render(line)
		}
		b.WriteString(line)
		b.WriteString("\n")
		lines++
	}
	b.WriteString(strings.Repeat("\n", max(0, h-1-lines)))
	return b.String()
}

func (m *tuiModel) renderDetail() {
	if m.detail == nil {
		return
	}
	var buf bytes.Buffer
	printDetail(&buf, m.detail, false)
	width := max(20, m.width-2)
	var lines []string
	for _, l := range strings.Split(strings.TrimRight(buf.String(), "\n"), "\n") {
		lines = append(lines, strings.Split(ansi.Hardwrap(l, width, true), "\n")...)
	}
	m.detailLines = lines
}

func (m *tuiModel) renderDetailView() string {
	h := m.bodyHeight()
	var b strings.Builder
	if m.detail == nil {
		b.WriteString(tuiDim.Render(fmt.Sprintf("  loading #%d…", m.detailID)))
		b.WriteString(strings.Repeat("\n", h))
		return b.String()
	}
	start := max(0, min(m.detailScroll, len(m.detailLines)-1))
	end := min(len(m.detailLines), start+h)
	for _, l := range m.detailLines[start:end] {
		b.WriteString(l)
		b.WriteString("\n")
	}
	b.WriteString(strings.Repeat("\n", max(0, h-(end-start))))
	return b.String()
}

// fit pads or truncates a plain string to exactly n cells.
func fit(s string, n int) string {
	if n <= 0 {
		return ""
	}
	w := ansi.StringWidth(s)
	if w > n {
		return ansi.Truncate(s, n, "…")
	}
	return s + strings.Repeat(" ", n-w)
}
