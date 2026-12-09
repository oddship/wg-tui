package ui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/atotto/clipboard"
	"github.com/charmbracelet/bubbles/help"
	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/oddship/wg-tui/internal/api"
	"github.com/oddship/wg-tui/internal/cache"
	cfgpkg "github.com/oddship/wg-tui/internal/config"
	"github.com/oddship/wg-tui/internal/search"
	sshpkg "github.com/oddship/wg-tui/internal/ssh"
)

type mode int

const (
	modeBrowse mode = iota
	modeOnboarding
	modeConfig
	modeTunnelForm
	modeRsyncForm
	modeTunnel
	modeProfiles
)

type Model struct {
	cfgPath              string
	cacheDirOverride     string
	profileOverride      string
	profileLoading       bool
	configSaving         bool
	configSaveGeneration uint64
	quitAfterConfigSave  bool
	startupBlocked       bool
	recoveryNotice       string
	cfg                  cfgpkg.Config
	keys                 cfgpkg.KeyMap
	client               *api.Client
	tunnel               tunnelSession

	searchBox     textinput.Model
	searchFocused bool
	detailScroll  int
	help          help.Model
	mode          mode
	status        string
	showHelp      bool

	targets  []api.Target
	filtered []api.Target
	selected int
	index    search.Index
	snapshot cache.Snapshot

	formTitle            string
	formIndex            int
	fields               []formField
	formStatus           string
	formProfile          string
	profileIndex         int
	pendingTunnelTarget  string
	pendingRsyncTarget   string
	rsyncLastTool        string
	rsyncLastDirection   string
	rsyncLastRsyncFlags  string
	rsyncLastScpFlags    string
	rsyncLastLocalPath   string
	rsyncLastRemotePath  string
	recentTargets        []string
	tunnelLastRemotePort int
	tunnelLastLocalPort  int
	tunnelLocalTouched   bool
	tunnelAutoLocalValue string
	width                int
	height               int
	tunnelBack           key.Binding
	tunnelReconnect      key.Binding
	tunnelClose          key.Binding
	skipInit             bool
}

type formField struct {
	columns     []targetColumnChoice
	columnIndex int
	key         string
	label       string
	input       textinput.Model
	hint        string
	options     []string
	optionIndex int
}

type loadedMsg struct {
	migrationFailed bool
	notice          string
	cfg             cfgpkg.Config
	snapshot        cache.Snapshot
	state           cache.State
	status          string
	err             error
}

type refreshMsg struct {
	client   *api.Client
	profile  string
	snapshot cache.Snapshot
	status   string
	err      error
}

type configSavedMsg struct {
	generation uint64
	localOnly  bool
	cfg        cfgpkg.Config
	snapshot   cache.Snapshot
	status     string
	err        error
	notice     string
}

const (
	searchPlaceholderIdle    = "Type / to search targets"
	searchPlaceholderFocused = "Type to search - ctrl+j/k to move, esc to exit"
	recentTargetLimit        = 10
	recentTargetMarker       = "↺"
)

type Option func(*Model)

func WithCacheDirOverride(dir string) Option {
	return func(m *Model) {
		m.cacheDirOverride = strings.TrimSpace(dir)
	}
}

func WithProfile(name string) Option {
	return func(m *Model) {
		m.profileOverride = strings.TrimSpace(name)
	}
}

func New(cfgPath string, opts ...Option) Model {
	ti := textinput.New()
	ti.Placeholder = searchPlaceholderIdle
	ti.Prompt = "search> "
	ti.Blur()

	m := Model{
		cfgPath:   cfgPath,
		searchBox: ti,
		help:      help.New(),
		status:    "loading...",
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&m)
		}
	}
	m.help.ShowAll = false
	m.initTunnelBindings()
	return m
}

func (m Model) Init() tea.Cmd {
	if m.skipInit {
		return nil
	}
	return loadCmd(m.cfgPath, m.cacheDirOverride, m.profileOverride)
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.setWindowSize(msg)
		return m, nil
	case loadedMsg:
		return m.handleLoaded(msg)
	case refreshMsg:
		return m.handleRefresh(msg)
	case profileLoadedMsg:
		return m.handleProfileLoaded(msg)
	case configSavedMsg:
		return m.handleConfigSaved(msg)
	case sshpkg.ExecFinishedMsg:
		return m.handleSSHFinished(msg)
	case tunnelStartedMsg:
		return m.handleTunnelStarted(msg)
	case rsyncFinishedMsg:
		return m.handleRsyncFinished(msg)
	case tea.KeyMsg:
		if m.configSaving {
			if msg.String() == "ctrl+c" {
				m.quitAfterConfigSave = true
				m.formStatus = "finishing config save before exit..."
			}
			return m, nil
		}
		if msg.String() == "ctrl+c" {
			m.stopTunnel()
			return m, tea.Quit
		}
		if m.profileLoading || m.startupBlocked {
			return m, nil
		}
		switch m.mode {
		case modeBrowse:
			return m.updateBrowse(msg)
		case modeOnboarding, modeConfig:
			return m.updateConfigForm(msg)
		case modeTunnelForm:
			return m.updateTunnelForm(msg)
		case modeRsyncForm:
			return m.updateRsyncForm(msg)
		case modeTunnel:
			return m.updateTunnel(msg)
		case modeProfiles:
			return m.updateProfilePicker(msg)
		default:
			return m, nil
		}
	}

	if m.mode == modeBrowse && m.searchFocused {
		return m.updateSearchInput(msg)
	}

	return m, nil
}

func (m *Model) setWindowSize(msg tea.WindowSizeMsg) {
	m.width, m.height = msg.Width, msg.Height
	m.searchBox.Width = max(20, msg.Width-14)
	m.help.Width = msg.Width
}

func (m Model) handleLoaded(msg loadedMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		m.cfg = cfgpkg.Default()
		m.keys = cfgpkg.NewKeyMap(m.cfg.Keys)
		m.mode = modeOnboarding
		m.startForm(false)
		m.formStatus = firstNonEmpty(msg.status, msg.err.Error())
		m.status = m.formStatus
		return m, nil
	}

	m.applyConfig(msg.cfg)
	m.recoveryNotice = msg.notice
	m.startupBlocked = msg.migrationFailed
	m.focusSearch("")
	return m.showCached(msg.snapshot, msg.state, msg.status)
}

func (m Model) showCached(snap cache.Snapshot, state cache.State, status string) (tea.Model, tea.Cmd) {
	m.applyState(state)
	m.snapshot = snap
	m.status = status
	if reason := cacheRejectionReason(m.cfg, m.snapshot); reason != "" {
		m.snapshot = cache.Snapshot{}
		m.status = reason
	}
	m.applyConnectionInfo(m.snapshot.Info)
	m.setTargets(m.snapshot.Targets)
	if !m.startupBlocked && (m.snapshot.FetchedAt.IsZero() || cache.IsStale(m.snapshot, m.cfg.Cache.TTL)) {
		m.status = joinStatus(m.status, "refreshing in background...")
		return m, refreshCmd(m.cfg.Profile, m.client)
	}

	return m, nil
}

func (m Model) handleRefresh(msg refreshMsg) (tea.Model, tea.Cmd) {
	if msg.client != m.client || msg.profile != m.cfg.Profile || m.profileLoading || m.startupBlocked {
		return m, nil
	}
	if msg.err != nil {
		m.status = msg.err.Error()
		if reason := cacheRejectionReason(m.cfg, m.snapshot); reason != "" {
			m.snapshot = cache.Snapshot{}
			m.setTargets(nil)
			m.status = joinStatus(m.status, reason)
		}
		return m, nil
	}

	m.applySnapshot(msg.snapshot)
	m.status = msg.status
	if _, ok := m.selectedTarget(); !ok && len(m.filtered) > 0 {
		m.status = joinStatus(m.status, "selected target unavailable; choose another target")
	}
	return m, nil
}

func (m Model) handleConfigSaved(msg configSavedMsg) (tea.Model, tea.Cmd) {
	if !m.configSaving || msg.generation != m.configSaveGeneration {
		return m, nil
	}
	m.configSaving = false
	var cmd tea.Cmd
	if m.quitAfterConfigSave {
		m.quitAfterConfigSave = false
		_ = m.stopTunnel()
		cmd = tea.Quit
	}
	if msg.err != nil {
		m.formStatus = msg.err.Error()
		m.status = msg.err.Error()
		return m, cmd
	}

	newProfile := msg.cfg.Profile != m.cfg.Profile && m.formProfile == ""
	m.applyConfig(msg.cfg)
	if newProfile {
		m.applyState(cache.State{})
	}
	if !msg.localOnly {
		m.applySnapshot(msg.snapshot)
	}
	m.persistLastProfile()
	if msg.notice != "" {
		m.recoveryNotice = msg.notice
	}
	m.status = msg.status
	if m.mode == modeOnboarding {
		m.focusSearch("")
	}
	m.mode = modeBrowse
	m.formStatus = ""
	return m, cmd
}

func (m Model) handleSSHFinished(msg sshpkg.ExecFinishedMsg) (tea.Model, tea.Cmd) {
	if msg.ConfigUpdated {
		m.applyConfig(msg.Config)
	}
	if msg.Err != nil {
		m.status = msg.Err.Error()
	} else {
		m.status = firstNonEmpty(msg.Status, "ssh session ended")
	}
	if m.cfg.UI.QuitAfterSSH && sshSessionEnded(msg.Err) {
		m.stopTunnel()
		return m, tea.Quit
	}
	return m, nil
}

// sshSessionEnded is false when ssh itself failed (exit 255 or no exit status).
func sshSessionEnded(err error) bool {
	if err == nil {
		return true
	}
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr) && exitErr.ExitCode() != 255
}

func (m Model) handleRsyncFinished(msg rsyncFinishedMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		m.status = fmt.Sprintf("%s %s failed: %v", msg.tool, msg.direction, msg.err)
		return m, nil
	}
	m.status = fmt.Sprintf("%s %s complete", msg.tool, msg.direction)
	return m, nil
}

func (m Model) updateBrowse(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if msg.String() == "alt+up" || msg.String() == "alt+down" {
		if m.cfg.UI.DetailsPane != "right" || m.width < 72 {
			delta := 1
			if msg.String() == "alt+up" {
				delta = -1
			}
			_, height := m.browsePaneHeights()
			m.detailScroll = clamp(m.detailScroll+delta, 0, max(0, len(m.stackedDetailRows(max(1, m.width-4)))-max(1, height-4)))
			return m, nil
		}
	}

	if m.searchFocused {
		return m.updateBrowseWhileSearching(msg)
	}

	switch {
	case key.Matches(msg, m.keys.Quit):
		return m, tea.Quit
	case key.Matches(msg, m.keys.Help):
		m.toggleHelp()
	case key.Matches(msg, m.keys.Search):
		m.focusSearch("search focused")
	case key.Matches(msg, m.keys.Clear):
		m.clearSearch()
	case key.Matches(msg, m.keys.Up):
		m.moveSelection(-1)
	case key.Matches(msg, m.keys.Down):
		m.moveSelection(1)
	case key.Matches(msg, m.keys.PageUp):
		m.moveSelection(-m.visibleRows())
	case key.Matches(msg, m.keys.PageDown):
		m.moveSelection(m.visibleRows())
	case key.Matches(msg, m.keys.Refresh):
		m.status = "refreshing..."
		return m, refreshCmd(m.cfg.Profile, m.client)
	case key.Matches(msg, m.keys.EditConfig):
		m.openConfigEditor()
	case key.Matches(msg, m.keys.Profile):
		m.openProfilePicker()
	case key.Matches(msg, m.keys.Connect):
		return m.connectSelected()
	case key.Matches(msg, m.keys.Tunnel):
		m.startTunnelFormForSelection()
	case key.Matches(msg, m.keys.Rsync):
		return m.startRsyncFormForSelection()
	case key.Matches(msg, m.keys.Copy):
		m.copySelectedCommand()
	default:
		if msg.Type == tea.KeyRunes || msg.Type == tea.KeySpace {
			m.focusSearch("")
			return m.updateSearchInput(msg)
		}
	}

	return m, nil
}

func (m Model) updateBrowseWhileSearching(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch {
	case msg.Type == tea.KeyUp, msg.Type == tea.KeyCtrlK:
		m.moveSelection(-1)
		return m, nil
	case msg.Type == tea.KeyDown, msg.Type == tea.KeyCtrlJ:
		m.moveSelection(1)
		return m, nil
	// Aliases like ctrl+f stay with the search input for cursor movement.
	case msg.Type == tea.KeyPgUp:
		m.moveSelection(-m.visibleRows())
		return m, nil
	case msg.Type == tea.KeyPgDown:
		m.moveSelection(m.visibleRows())
		return m, nil
	case key.Matches(msg, m.keys.Search):
		return m, nil
	case key.Matches(msg, m.keys.Clear):
		m.clearOrBlurSearch()
		return m, nil
	case key.Matches(msg, m.keys.Connect):
		return m.connectSelected()
	default:
		return m.updateSearchInput(msg)
	}
}

func (m Model) updateSearchInput(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	m.searchBox, cmd = m.searchBox.Update(msg)
	m.applyFilter()
	if m.selected < 0 && len(m.filtered) > 0 {
		m.selected = 0
	}
	return m, cmd
}

func (m *Model) applyConfig(cfg cfgpkg.Config) {
	// Reuse the client for local preference changes so a valid refresh can
	// finish. Connection changes create a new identity, invalidating old work.
	if m.client == nil || m.cfg.Profile != cfg.Profile || m.cfg.Server != cfg.Server || !reflect.DeepEqual(m.cfg.SSH, cfg.SSH) {
		m.client = api.New(cfg)
	}
	m.cfg = cfg
	m.keys = cfgpkg.NewKeyMap(cfg.Keys)
}

func (m Model) cacheDir() string {
	return profileCacheDir(resolveCacheDir(m.cfg.Cache.Dir, m.cacheDirOverride), m.cfg.Profile)
}

func profileCacheDir(dir, profile string) string {
	if dir == "" || profile == "" {
		return dir
	}
	return filepath.Join(dir, profile)
}

func resolveCacheDir(configDir, override string) string {
	if strings.TrimSpace(override) != "" {
		return strings.TrimSpace(override)
	}
	return strings.TrimSpace(configDir)
}

func (m *Model) applyState(state cache.State) {
	m.rsyncLastTool = state.Transfer.Tool
	m.rsyncLastDirection = state.Transfer.Direction
	m.rsyncLastRsyncFlags = state.Transfer.RsyncFlags
	m.rsyncLastScpFlags = state.Transfer.ScpFlags
	m.rsyncLastLocalPath = state.Transfer.LocalPath
	m.rsyncLastRemotePath = state.Transfer.RemotePath
	m.recentTargets = append([]string(nil), state.RecentTargets...)
}

func (m Model) stateSnapshot() cache.State {
	return cache.State{
		Transfer: cache.TransferState{
			Tool:       m.rsyncLastTool,
			Direction:  m.rsyncLastDirection,
			RsyncFlags: m.rsyncLastRsyncFlags,
			ScpFlags:   m.rsyncLastScpFlags,
			LocalPath:  m.rsyncLastLocalPath,
			RemotePath: m.rsyncLastRemotePath,
		},
		RecentTargets: append([]string(nil), m.recentTargets...),
	}
}

func (m *Model) recordTargetUse(name string) {
	name = strings.TrimSpace(name)
	if name == "" {
		return
	}

	m.recentTargets = updatedRecentTargets(m.recentTargets, name, recentTargetLimit)
	m.rebuildTargetIndex()
	m.selectTargetByName(name)
	m.persistState()
}

func updatedRecentTargets(current []string, name string, limit int) []string {
	updated := []string{name}
	for _, existing := range current {
		existing = strings.TrimSpace(existing)
		if existing == "" || existing == name {
			continue
		}
		updated = append(updated, existing)
		if len(updated) == limit {
			break
		}
	}
	return updated
}

func (m *Model) rebuildTargetIndex() {
	m.index = search.New(m.targets, m.recentTargets...)
	m.applyFilter()
}

func (m *Model) selectTargetByName(name string) {
	for i, target := range m.filtered {
		if target.Name == name {
			m.selected = i
			return
		}
	}
}

func (m *Model) persistState() {
	if strings.TrimSpace(m.cacheDir()) == "" {
		return
	}
	_ = cache.SaveState(m.cacheDir(), m.stateSnapshot())
}

func (m *Model) persistLastProfile() {
	if dir := resolveCacheDir(m.cfg.Cache.Dir, m.cacheDirOverride); dir != "" {
		_ = cache.SaveLastProfile(dir, m.cfg.Profile)
	}
}

func (m *Model) applySnapshot(snap cache.Snapshot) {
	m.snapshot = snap
	if cacheDir := m.cacheDir(); cacheDir != "" {
		_ = cache.Save(cacheDir, snap)
	}
	m.applyConnectionInfo(snap.Info)
	m.setTargets(snap.Targets)
}

func (m *Model) applyConnectionInfo(info api.Info) {
	if info.Ports.SSH != 0 && (m.cfg.SSH.Port == 0 || m.cfg.SSH.Port == 2222) {
		m.cfg.SSH.Port = info.Ports.SSH
	}
}

func (m *Model) setTargets(targets []api.Target) {
	previous, hadSelection := m.selectedTarget()
	requireSelection := m.selected < 0
	m.targets = targets
	m.rebuildTargetIndex()
	if hadSelection {
		m.selected = -1
		m.selectTargetByName(previous.Name)
	} else if requireSelection {
		m.selected = -1
	}
}

func (m Model) selectedTarget() (api.Target, bool) {
	if m.selected < 0 || m.selected >= len(m.filtered) {
		return api.Target{}, false
	}
	return m.filtered[m.selected], true
}

func (m *Model) applyFilter() {
	m.filtered = m.index.Filter(m.searchBox.Value())
	m.detailScroll = 0
	if m.selected >= len(m.filtered) {
		m.selected = max(0, len(m.filtered)-1)
	}
}

func (m *Model) moveSelection(delta int) {
	if len(m.filtered) == 0 {
		m.selected = -1
		return
	}
	m.selected = clamp(m.selected+delta, 0, len(m.filtered)-1)
	m.detailScroll = 0
}

// visibleRows returns the list pane's row capacity, also the page up/down distance.
func (m Model) visibleRows() int {
	listHeight, _ := m.browsePaneHeights()
	return max(1, listHeight-5)
}

func (m *Model) toggleHelp() {
	m.showHelp = !m.showHelp
	m.help.ShowAll = m.showHelp
}

func (m *Model) focusSearch(status string) {
	m.searchFocused = true
	m.searchBox.Placeholder = searchPlaceholderFocused
	m.searchBox.Focus()
	if status != "" {
		m.status = status
	}
}

func (m *Model) blurSearch() {
	m.searchFocused = false
	m.searchBox.Placeholder = searchPlaceholderIdle
	m.searchBox.Blur()
}

func (m *Model) clearSearch() {
	if m.searchBox.Value() == "" {
		return
	}
	m.searchBox.SetValue("")
	m.applyFilter()
	m.status = fmt.Sprintf("showing %d targets", len(m.filtered))
}

func (m *Model) clearOrBlurSearch() {
	if m.searchFocused {
		m.blurSearch()
		m.status = fmt.Sprintf("search blurred - %d targets filtered", len(m.filtered))
		return
	}
	if m.searchBox.Value() != "" {
		m.clearSearch()
		return
	}
	m.status = "search cleared"
}

func (m *Model) openConfigEditor() {
	m.mode = modeConfig
	m.startForm(true)
	m.formStatus = "edit config and press enter to save"
}

func (m Model) connectSelected() (tea.Model, tea.Cmd) {
	selected, ok := m.selectedTarget()
	if !ok {
		m.status = "choose a target before connecting"
		return m, nil
	}
	target := selected.Name
	m.recordTargetUse(target)
	return m, sshpkg.ExecCmd(m.cfgPath, m.cfg, target)
}

func (m *Model) copySelectedCommand() {
	selected, ok := m.selectedTarget()
	if !ok {
		m.status = "no target selected"
		return
	}
	bin, args := sshpkg.ShellCommand(m.cfg, selected.Name)
	if err := clipboard.WriteAll(commandText(bin, args)); err != nil {
		m.status = err.Error()
		return
	}
	m.status = "ssh command copied"
}

func loadCmd(cfgPath, cacheDirOverride, profile string) tea.Cmd {
	return func() tea.Msg {
		if _, err := os.Stat(cfgPath); err != nil {
			if os.IsNotExist(err) {
				return loadedMsg{err: err, status: "no config found - complete onboarding"}
			}
			return loadedMsg{err: err, status: err.Error()}
		}

		cfg, err := cfgpkg.Load(cfgPath)
		if err != nil {
			return loadedMsg{err: err, status: "failed to load config - fix values below"}
		}

		rootDir := resolveCacheDir(cfg.Cache.Dir, cacheDirOverride)
		notice := ""
		legacyDir := ""
		if cfg.Legacy {
			dest := profileCacheDir(rootDir, cfgpkg.DefaultProfileName)
			if _, err := os.Stat(dest); os.IsNotExist(err) {
				backup, err := cache.CopyProfile(rootDir, cfgPath, rootDir, dest, nil)
				if err != nil {
					notice = fmt.Sprintf("Cache migration stopped: %v. Original files retained at %s. Backup: %s. Press ctrl+c to exit, fix the backup error, then restart wgt. Changes are disabled.", err, rootDir, backup)
					legacyDir = rootDir
				} else {
					notice = recoveryMessage(backup)
				}
			}
		}
		profileStatus := ""
		switch {
		case profile != "":
			if err := cfg.Use(profile); err != nil {
				profileStatus = fmt.Sprintf("%v - using %s", err, cfg.Profile)
			}
		case rootDir != "":
			if last := cache.LoadLastProfile(rootDir); last != "" {
				_ = cfg.Use(last)
			}
		}

		cacheDir := profileCacheDir(rootDir, cfg.Profile)
		if legacyDir != "" && cfg.Profile == cfgpkg.DefaultProfileName {
			cacheDir = legacyDir
		}
		snap, state, status := loadCache(cacheDir)
		return loadedMsg{migrationFailed: legacyDir != "", notice: notice, cfg: cfg, snapshot: snap, state: state, status: joinStatus(profileStatus, status)}
	}
}

func loadCache(cacheDir string) (cache.Snapshot, cache.State, string) {
	snap, err := cache.Load(cacheDir)
	state, stateErr := cache.LoadState(cacheDir)
	status := "loaded config"
	switch {
	case err == nil:
		status = fmt.Sprintf("loaded %d cached targets", len(snap.Targets))
	case !cache.Missing(err):
		status = "cache unavailable"
	}

	if stateErr != nil && !cache.Missing(stateErr) {
		status = joinStatus(status, "state unavailable")
	}
	return snap, state, status
}

func refreshCmd(profile string, client *api.Client) tea.Cmd {
	return func() tea.Msg {
		if client == nil {
			return refreshMsg{client: client, profile: profile, err: fmt.Errorf("client not configured")}
		}

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		info, err := client.GetInfo(ctx)
		if err != nil {
			return refreshMsg{client: client, profile: profile, err: err}
		}
		targets, err := client.GetTargets(ctx)
		if err != nil {
			return refreshMsg{client: client, profile: profile, err: err}
		}

		snap := cache.Snapshot{FetchedAt: time.Now(), Info: info, Targets: targets}
		return refreshMsg{client: client, profile: profile, snapshot: snap, status: fmt.Sprintf("refreshed %d targets", len(targets))}
	}
}

// beginConfigSave allows one save at a time, including its disk writes.
func (m Model) beginConfigSave(cfg cfgpkg.Config) (tea.Model, tea.Cmd) {
	if m.configSaving {
		return m, nil
	}
	m.configSaving = true
	m.configSaveGeneration++
	m.formStatus = "saving config... navigation is paused until the save finishes"
	generation := m.configSaveGeneration
	save := m.saveConfigCmd(cfg)
	return m, func() tea.Msg {
		msg := save().(configSavedMsg)
		msg.generation = generation
		return msg
	}
}

// Local preferences, including profile names, do not require the API.
func (m Model) saveConfigCmd(cfg cfgpkg.Config) tea.Cmd {
	previous := m.cfg
	_ = deriveSSHHost(&previous)
	rootDir, oldProfile, state := resolveCacheDir(m.cfg.Cache.Dir, m.cacheDirOverride), m.formProfile, m.stateSnapshot()
	if m.mode == modeConfig && oldProfile != "" && reflect.DeepEqual(previous.Server, cfg.Server) && reflect.DeepEqual(previous.SSH, cfg.SSH) {
		return func() tea.Msg {
			msg := persistConfig(m.cfgPath, cfg, rootDir, oldProfile, state)
			msg.localOnly = true
			msg.status = "config saved"
			return msg
		}
	}
	return validateAndSaveCmd(m.cfgPath, cfg, rootDir, oldProfile, state)
}

// Both local saves and validated connection changes use the same backup and
// profile-state transaction.
func persistConfig(cfgPath string, cfg cfgpkg.Config, rootDir, oldProfile string, state cache.State) configSavedMsg {
	notice, renamedDir := "", ""
	if oldProfile != "" && oldProfile != cfg.Profile {
		renamedDir = profileCacheDir(rootDir, cfg.Profile)
		backup, err := cache.CopyProfile(rootDir, cfgPath, profileCacheDir(rootDir, oldProfile), renamedDir, &state)
		if err != nil {
			return configSavedMsg{err: fmt.Errorf("rename stopped: %w (backup: %s)", err, backup)}
		}
		notice = recoveryMessage(backup)
	}
	if err := cfgpkg.Save(cfgPath, cfg); err != nil {
		if renamedDir != "" {
			_ = os.RemoveAll(renamedDir)
		}
		return configSavedMsg{err: err}
	}
	return configSavedMsg{cfg: cfg, notice: notice}
}

func validateAndSaveCmd(cfgPath string, cfg cfgpkg.Config, rootDir, oldProfile string, state cache.State) tea.Cmd {
	return func() tea.Msg {
		client := api.New(cfg)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		info, err := client.GetInfo(ctx)
		if err != nil {
			return configSavedMsg{err: fmt.Errorf("validation failed: %w", err)}
		}
		targets, err := client.GetTargets(ctx)
		if err != nil {
			return configSavedMsg{err: fmt.Errorf("validation failed: %w", err)}
		}

		snap := cache.Snapshot{FetchedAt: time.Now(), Info: info, Targets: targets}
		msg := persistConfig(cfgPath, cfg, rootDir, oldProfile, state)
		if msg.err != nil {
			return msg
		}
		msg.snapshot = snap
		msg.status = fmt.Sprintf("config saved - loaded %d targets", len(targets))
		return msg
	}
}

func recoveryMessage(backup string) string {
	return fmt.Sprintf("Saved a backup at %s. To restore: close wgt, follow %s, then restart.", backup, filepath.Join(backup, "RESTORE.txt"))
}

func (m Model) View() string {
	switch m.mode {
	case modeBrowse:
		return m.viewBrowse()
	case modeTunnel:
		return m.viewTunnel()
	case modeProfiles:
		return m.viewProfiles()
	default:
		return m.viewForm()
	}
}

var (
	titleStyle        = lipgloss.NewStyle().Bold(true)
	mutedStyle        = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "240", Dark: "250"})
	selectedStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("205")).Bold(true)
	panelStyle        = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).Padding(0, 1)
	headerStyle       = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("12"))
	statusBarStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("230")).Background(lipgloss.Color("238")).Padding(0, 1)
	searchFocusStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("10"))
	appBadgeStyle     = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("230")).Background(lipgloss.Color("12")).Padding(0, 1)
	modeActiveStyle   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("230")).Background(lipgloss.Color("205")).Padding(0, 1)
	modeInactiveStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("252")).Background(lipgloss.Color("239")).Padding(0, 1)
	actionsBarStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("230")).Background(lipgloss.Color("236")).Padding(0, 1)
	actionKeyStyle    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("229"))
	actionDescStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("255"))
	actionSepStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("250"))
)

func (m Model) viewBrowse() string {
	if m.width == 0 {
		m.width = 100
	}

	listHeight, detailHeight := m.browsePaneHeights()

	var body string
	if m.cfg.UI.DetailsPane == "right" && m.width >= 72 {
		leftWidth := m.width * 2 / 3
		rightWidth := m.width - leftWidth
		body = lipgloss.JoinHorizontal(lipgloss.Top,
			renderBoundedPanel(m.listView(leftWidth-4), leftWidth, listHeight),
			renderBoundedPanel(m.detailView(rightWidth-4), rightWidth, detailHeight))
	} else {
		body = lipgloss.JoinVertical(lipgloss.Left,
			renderBoundedPanel(m.listView(m.width-4), m.width, listHeight),
			renderBoundedPanel(m.stackedDetailView(m.width-4), m.width, detailHeight))
	}
	searchLabel := mutedStyle.Render("Search")
	if m.searchFocused {
		searchLabel = searchFocusStyle.Render("Search")
	}

	rows := []string{
		m.viewTopChrome("wgt", m.browseTitleText(), m.browseHelpBindings().short),
		searchLabel,
		m.searchBox.View(),
		body,
	}
	if m.recoveryNotice != "" {
		rows = append(rows, m.viewRecoveryNotice())
	}
	rows = append(rows, statusBarStyle.Width(max(0, m.width-2)).Render(m.status))
	return strings.Join(rows, "\n")
}

func (m Model) viewRecoveryNotice() string {
	width := m.width
	if width == 0 {
		width = 100
	}
	return lipgloss.NewStyle().Width(max(20, width-4)).Render(m.recoveryNotice)
}

func (m Model) listView(width int) string {
	rows := []string{headerStyle.Render("Targets")}
	if len(m.filtered) == 0 {
		rows = append(rows, mutedStyle.Render("No targets match the current query."))
		return strings.Join(rows, "\n")
	}

	available := m.visibleRows()
	start := max(0, m.selected-available+1)
	if m.selected < available {
		start = 0
	}
	end := min(len(m.filtered), start+available)

	table := renderTargetTable(m.filtered, width, m.selected, m.isRecentTarget, m.cfg.UI)
	rows = append(rows, table[0])
	rows = append(rows, table[start+1:end+1]...)
	if start > 0 || end < len(m.filtered) {
		rows = append(rows, mutedStyle.Render(fmt.Sprintf("showing %d-%d of %d", start+1, end, len(m.filtered))))
	}

	return strings.Join(rows, "\n")
}

func (m Model) detailView(width int) string {
	rows := []string{headerStyle.Render("Details")}
	t, ok := m.selectedTarget()
	if !ok {
		rows = append(rows, mutedStyle.Render("No target selected. Use up/down to choose."))
		return strings.Join(rows, "\n")
	}

	rows = append(rows,
		titleStyle.Render(t.Name),
		fmt.Sprintf("kind: %s", fallback(t.Kind, "-")),
		fmt.Sprintf("group: %s", fallback(t.Group.Name, "-")),
	)
	if t.ExternalHost != "" {
		rows = append(rows, fmt.Sprintf("external host: %s", t.ExternalHost))
	}
	if t.DefaultDatabaseName != "" {
		rows = append(rows, fmt.Sprintf("default db: %s", t.DefaultDatabaseName))
	}
	if t.Description != "" {
		rows = append(rows, "", lipgloss.NewStyle().Width(width).Render(t.Description))
	}
	bin, args := sshpkg.ShellCommand(m.cfg, t.Name)
	rows = append(rows, commandPreviewRows("SSH command", commandText(bin, args), width)...)
	if !m.snapshot.FetchedAt.IsZero() {
		freshness := "fresh"
		if cache.IsStale(m.snapshot, m.cfg.Cache.TTL) {
			freshness = "stale"
		}
		rows = append(rows, "", mutedStyle.Render(fmt.Sprintf("cache: %s (%s)", freshness, m.snapshot.FetchedAt.Format(time.RFC822))))
	}
	return strings.Join(rows, "\n")
}

func (m Model) browseTitleText() string {
	if m.searchFocused {
		return ""
	}
	if strings.TrimSpace(m.searchBox.Value()) != "" {
		return "Search results"
	}
	return "Browse targets"
}

func (m Model) viewTopChrome(title, summary string, bindings []key.Binding) string {
	header := lipgloss.JoinHorizontal(lipgloss.Center,
		appBadgeStyle.Render(title),
		" ",
		modeActiveStyle.Render(m.currentPageLabel()),
	)
	if m.showProfileBadge() {
		label := m.cfg.Profile + " (profile)"
		header = lipgloss.JoinHorizontal(lipgloss.Center, header, " ", modeInactiveStyle.Render(label))
	}
	rows := []string{header}
	if strings.TrimSpace(summary) != "" {
		rows = append(rows, mutedStyle.Render(summary))
	}
	if m.showHelp && len(bindings) > 0 {
		full := m.browseHelpBindings().full
		if m.mode == modeTunnel {
			full = m.tunnelHelpBindings().full
		}
		bindings = nil
		for _, group := range full {
			bindings = append(bindings, group...)
		}
		rows = append(rows, headerStyle.Render("Keyboard shortcuts"))
	}
	if shortcuts := renderShortcutBar(bindings, m.width); shortcuts != "" {
		rows = append(rows, shortcuts)
	}
	return strings.Join(rows, "\n")
}

func (m Model) showProfileBadge() bool {
	switch {
	case m.mode == modeOnboarding, m.mode == modeConfig && m.formProfile == "":
		return false
	default:
		return strings.TrimSpace(m.cfg.Profile) != ""
	}
}

func (m Model) currentPageLabel() string {
	if m.mode == modeBrowse && (m.searchFocused || strings.TrimSpace(m.searchBox.Value()) != "") {
		return "search"
	}
	switch m.mode {
	case modeBrowse:
		return "browse"
	case modeTunnelForm, modeTunnel:
		return "tunnel"
	case modeRsyncForm:
		return "transfer"
	case modeConfig:
		return "config"
	case modeOnboarding:
		return "onboarding"
	case modeProfiles:
		return "profiles"
	default:
		return "browse"
	}
}

func commandText(bin string, args []string) string {
	parts := append([]string{bin}, args...)
	return strings.TrimSpace(strings.Join(parts, " "))
}

func commandPreviewRows(label, command string, width int) []string {
	return commandPreviewRowsWithHint(label, command, "press c to copy this command", width)
}

func commandPreviewRowsWithHint(label, command, hint string, width int) []string {
	command = strings.TrimSpace(command)
	if command == "" {
		return nil
	}
	return []string{
		"",
		headerStyle.Render(label),
		lipgloss.NewStyle().Width(width).Render(command),
		mutedStyle.Render(hint),
	}
}

func renderShortcutBar(bindings []key.Binding, width int) string {
	parts := make([]string, 0, len(bindings))
	for _, binding := range bindings {
		if !binding.Enabled() {
			continue
		}
		help := binding.Help()
		if strings.TrimSpace(help.Key) == "" || strings.TrimSpace(help.Desc) == "" {
			continue
		}
		parts = append(parts, actionKeyStyle.Render(help.Key)+" "+actionDescStyle.Render(help.Desc))
	}
	if len(parts) == 0 {
		return ""
	}

	availableWidth := max(1, width-2)
	sep := actionSepStyle.Render("  •  ")
	lines := make([]string, 0, 2)
	current := ""
	for _, part := range parts {
		candidate := part
		if current != "" {
			candidate = current + sep + part
		}
		if current != "" && lipgloss.Width(candidate) > availableWidth {
			lines = append(lines, current)
			current = part
			continue
		}
		current = candidate
	}
	if current != "" {
		lines = append(lines, current)
	}

	return actionsBarStyle.Width(availableWidth + 2).Render(strings.Join(lines, "\n"))
}

func joinStatus(parts ...string) string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if strings.TrimSpace(p) != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, " ")
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func fallback(v, d string) string {
	if strings.TrimSpace(v) == "" {
		return d
	}
	return v
}

func (m Model) isRecentTarget(name string) bool {
	name = strings.TrimSpace(name)
	for _, recent := range m.recentTargets {
		if recent == name {
			return true
		}
	}
	return false
}

func truncate(s string, width int) string {
	if width <= 0 {
		return ""
	}
	if lipgloss.Width(s) <= width {
		return s
	}
	if width == 1 {
		return "…"
	}

	limit := width - 1
	runes := []rune(s)
	out := make([]rune, 0, len(runes))
	used := 0
	for _, r := range runes {
		rw := lipgloss.Width(string(r))
		if used+rw > limit {
			break
		}
		out = append(out, r)
		used += rw
	}
	return string(out) + "…"
}

func clamp(v, minV, maxV int) int {
	if v < minV {
		return minV
	}
	if v > maxV {
		return maxV
	}
	return v
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
