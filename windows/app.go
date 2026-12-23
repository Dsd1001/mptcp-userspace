package main

import (
	"context"
	"encoding/json"
	"io"
	"sync"
	"time"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

type App struct {
	ctx context.Context
	mu  sync.Mutex

	settings  diskSettings
	saved     *savedTunnel
	fromCache bool
	syncMu    sync.Mutex

	engineInput     io.WriteCloser
	engineCancel    context.CancelFunc
	engineDone      chan struct{}
	enginePID       int
	retryToken      uint64
	recoveryAttempt int
	eventAt         time.Time

	remoteCancel   context.CancelFunc
	updateManifest *windowsUpdateManifest
	tray           *windowsTray

	backgroundLaunch bool
	state            AppState
}

func NewApp() *App {
	settings, err := loadSettings()
	if err != nil {
		settings = defaultSettings()
	}
	a := &App{settings: settings}
	a.state = AppState{
		Version:        appVersion,
		Platform:       "windows",
		DesiredRunning: settings.DesiredRunning,
		Status:         "已停止",
		Update: UpdateView{
			Automatic: settings.AutomaticUpdates,
			Status:    "自动检查已启用",
		},
		Remote: RemoteView{
			Enabled: settings.RemoteEnabled,
			Server:  settings.RemoteServer,
			Status:  "关闭",
		},
	}
	if err != nil {
		a.state.Problem = "读取设置失败：" + err.Error()
	}
	a.loadTunnelLocked()
	a.refreshSettingsViewLocked()
	a.refreshTunnelViewLocked()
	a.refreshRemoteViewLocked()
	return a
}

func (a *App) startup(ctx context.Context) {
	a.mu.Lock()
	a.ctx = ctx
	resident := a.settings.BackgroundResident
	remoteEnabled := a.settings.RemoteEnabled
	desired := a.settings.DesiredRunning
	a.mu.Unlock()

	a.startTray()
	if err := setAutostart(resident || remoteEnabled); err != nil {
		a.setProblem("配置 Windows 登录启动失败：" + err.Error())
	}
	if err := verifyEngineBinary(); err != nil {
		a.setProblem(err.Error())
	}
	if remoteEnabled {
		a.startRemoteControlLoop()
	}
	go a.refreshLoop(ctx)
	if (resident || remoteEnabled) && desired {
		go func() {
			time.Sleep(700 * time.Millisecond)
			_ = a.Start()
		}()
	}
	if a.settings.AutomaticUpdates {
		go func() {
			time.Sleep(4 * time.Second)
			_, _ = a.CheckForUpdates(false)
		}()
	}
}

func (a *App) domReady(ctx context.Context) {
	a.mu.Lock()
	a.ctx = ctx
	a.mu.Unlock()
	a.emitState()
}

func (a *App) shutdown(ctx context.Context) {
	a.mu.Lock()
	if a.remoteCancel != nil {
		a.remoteCancel()
		a.remoteCancel = nil
	}
	tray := a.tray
	a.tray = nil
	cancel := a.engineCancel
	a.settings.DesiredRunning = a.state.DesiredRunning
	_ = saveSettings(a.settings)
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if tray != nil {
		tray.Close()
	}
}

func (a *App) GetState() AppState {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.snapshotLocked()
}

func (a *App) ShowWindow() {
	a.mu.Lock()
	ctx := a.ctx
	a.mu.Unlock()
	if ctx != nil {
		runtime.WindowUnminimise(ctx)
		runtime.Show(ctx)
	}
}

func (a *App) HideWindow() {
	a.mu.Lock()
	ctx := a.ctx
	a.mu.Unlock()
	if ctx != nil {
		runtime.Hide(ctx)
	}
}

func (a *App) Quit() {
	a.mu.Lock()
	ctx := a.ctx
	a.settings.DesiredRunning = false
	a.state.DesiredRunning = false
	_ = saveSettings(a.settings)
	a.mu.Unlock()
	_ = a.Stop()
	if ctx != nil {
		runtime.Quit(ctx)
	}
}

func (a *App) SetBackgroundResident(enabled bool) error {
	a.mu.Lock()
	a.settings.BackgroundResident = enabled
	remote := a.settings.RemoteEnabled
	if err := saveSettings(a.settings); err != nil {
		a.mu.Unlock()
		return err
	}
	a.refreshSettingsViewLocked()
	a.mu.Unlock()
	if err := setAutostart(enabled || remote); err != nil {
		return err
	}
	a.emitState()
	return nil
}

func (a *App) SetAutomaticUpdates(enabled bool) error {
	a.mu.Lock()
	a.settings.AutomaticUpdates = enabled
	a.state.Update.Automatic = enabled
	if enabled {
		a.state.Update.Status = "自动检查已启用"
	} else {
		a.state.Update.Status = "自动检查已关闭"
	}
	err := saveSettings(a.settings)
	a.refreshSettingsViewLocked()
	a.mu.Unlock()
	a.emitState()
	return err
}

func (a *App) Doctor() (string, error) {
	return runEngineOneShot("doctor", nil)
}

func (a *App) GetLogs() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.state.Logs...)
}

func (a *App) ClearLogs() {
	a.mu.Lock()
	a.state.Logs = nil
	a.mu.Unlock()
	a.emitState()
}

func (a *App) refreshSettingsViewLocked() {
	remoteDeviceID := ""
	if credential, err := a.remoteCredentialLocked(); err == nil && credential != nil {
		remoteDeviceID = credential.DeviceID
	}
	a.state.Settings = SettingsView{
		BackgroundResident: a.settings.BackgroundResident,
		AutomaticUpdates:   a.settings.AutomaticUpdates,
		RemoteEnabled:      a.settings.RemoteEnabled,
		RemoteServer:       a.settings.RemoteServer,
		RemoteDeviceID:     remoteDeviceID,
	}
	a.state.DesiredRunning = a.settings.DesiredRunning
}

func (a *App) appendLogLocked(message string) {
	if message == "" {
		return
	}
	line := time.Now().Format("15:04:05") + "  " + message
	a.state.Logs = append(a.state.Logs, line)
	if len(a.state.Logs) > 160 {
		a.state.Logs = append([]string(nil), a.state.Logs[len(a.state.Logs)-160:]...)
	}
}

func (a *App) setProblem(message string) {
	a.mu.Lock()
	a.state.Problem = message
	a.appendLogLocked(message)
	a.mu.Unlock()
	a.emitState()
}

func (a *App) snapshotLocked() AppState {
	data, _ := json.Marshal(a.state)
	var out AppState
	_ = json.Unmarshal(data, &out)
	return out
}

func (a *App) emitState() {
	a.mu.Lock()
	ctx := a.ctx
	snapshot := a.snapshotLocked()
	a.mu.Unlock()
	if ctx != nil {
		runtime.EventsEmit(ctx, "state", snapshot)
	}
}
