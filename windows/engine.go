package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

var backgroundRecoveryDelays = []time.Duration{time.Second, 2 * time.Second, 5 * time.Second, 10 * time.Second, 30 * time.Second}

func enginePath() (string, error) {
	if override := strings.TrimSpace(os.Getenv("MPTCP_WINDOWS_ENGINE")); override != "" {
		return override, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(exe), "mptcp-engine.exe"), nil
}

func verifyEngineBinary() error {
	path, err := enginePath()
	if err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("Windows MPX Engine 不可用（%s）: %w", path, err)
	}
	expected := strings.ToLower(strings.TrimSpace(expectedEngineSHA256))
	if expected == "" {
		return nil
	}
	sum := sha256.Sum256(data)
	actual := hex.EncodeToString(sum[:])
	if actual != expected {
		return fmt.Errorf("Windows MPX Engine 校验失败：expected %s, got %s", expected, actual)
	}
	return nil
}

func runEngineOneShot(command string, input []byte) (string, error) {
	if err := verifyEngineBinary(); err != nil {
		return "", err
	}
	path, err := enginePath()
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, command)
	prepareEngineCommand(cmd)
	if len(input) > 0 {
		cmd.Stdin = bytes.NewReader(input)
	}
	output, err := cmd.CombinedOutput()
	var last EngineEvent
	for _, line := range bytes.Split(output, []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var event EngineEvent
		if json.Unmarshal(line, &event) == nil && event.Kind != "" {
			last = event
		}
	}
	if ctx.Err() != nil {
		return "", fmt.Errorf("Engine %s 超时", command)
	}
	if err != nil {
		if last.Message != "" {
			return "", errors.New(last.Message)
		}
		return "", fmt.Errorf("Engine %s 失败: %w: %s", command, err, strings.TrimSpace(string(output)))
	}
	if last.Message != "" {
		return last.Message, nil
	}
	return strings.TrimSpace(string(output)), nil
}

func (a *App) Start() error {
	a.mu.Lock()
	if a.state.Running || a.state.Busy {
		a.mu.Unlock()
		return nil
	}
	needSync := a.saved == nil && a.endpointLocked() != ""
	a.mu.Unlock()
	if needSync {
		if err := a.SyncProvisioning(); err != nil {
			return err
		}
	}
	return a.startEngine(false, 0)
}

func (a *App) startEngine(recovery bool, attempt int) error {
	if err := verifyEngineBinary(); err != nil {
		return err
	}

	a.mu.Lock()
	if a.state.Running || a.state.Busy || a.engineCancel != nil {
		a.mu.Unlock()
		return nil
	}
	if a.saved == nil {
		a.mu.Unlock()
		return errors.New("还没有配置，请先填写同步地址并同步")
	}
	input, err := a.saved.Config.engineInput(a.settings.LocalLandings, a.settings.DisabledRoutes)
	if err != nil {
		a.mu.Unlock()
		return err
	}
	path, err := enginePath()
	if err != nil {
		a.mu.Unlock()
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, path, "run")
	prepareEngineCommand(cmd)
	// Standard input stays open: a later document updates the running engine.
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		a.mu.Unlock()
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		a.mu.Unlock()
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		cancel()
		a.mu.Unlock()
		return err
	}

	a.state.Busy = true
	a.state.Running = false
	if recovery {
		a.recoveryAttempt = attempt
		a.state.Status = fmt.Sprintf("自动恢复中 · 第 %d 次", attempt)
	} else {
		a.recoveryAttempt = 0
		a.state.Status = "正在启动…"
		a.state.Problem = ""
		a.retryToken++
	}
	a.state.Event = EngineEvent{}
	token := a.retryToken
	a.mu.Unlock()
	a.emitState()

	if err := cmd.Start(); err != nil {
		cancel()
		a.mu.Lock()
		a.state.Busy = false
		a.state.Status = "启动失败"
		a.state.Problem = err.Error()
		a.appendLogLocked("Engine 启动失败：" + err.Error())
		a.mu.Unlock()
		a.emitState()
		return err
	}

	tieErr := tieEngineToDesk(cmd)
	done := make(chan struct{})
	a.mu.Lock()
	a.engineInput = stdin
	if _, err := stdin.Write(append(input, '\n')); err != nil {
		a.appendLogLocked("配置未能送达 Engine：" + err.Error())
	}
	a.engineCancel = cancel
	a.engineDone = done
	if cmd.Process != nil {
		a.enginePID = cmd.Process.Pid
	}
	a.settings.DesiredRunning = true
	a.state.DesiredRunning = true
	_ = saveSettings(a.settings)
	a.appendLogLocked(fmt.Sprintf("Windows Userspace Engine 已启动 · PID %d", a.enginePID))
	if tieErr != nil {
		a.appendLogLocked("Engine 未能绑定到界面进程：" + tieErr.Error())
	}
	a.mu.Unlock()
	a.emitState()

	go a.scanEngineStdout(stdout, token)
	go a.scanEngineStderr(stderr, token)
	go a.waitEngine(cmd, ctx, cancel, done, token)
	return nil
}

func (a *App) Stop() error {
	a.mu.Lock()
	a.retryToken++
	a.settings.DesiredRunning = false
	a.state.DesiredRunning = false
	cancel := a.engineCancel
	done := a.engineDone
	if cancel == nil {
		a.state.Running = false
		a.state.Busy = false
		a.state.Status = "已停止"
		_ = saveSettings(a.settings)
		a.mu.Unlock()
		a.emitState()
		return nil
	}
	a.state.Status = "停止中…"
	a.state.Busy = true
	_ = saveSettings(a.settings)
	a.mu.Unlock()
	a.emitState()
	cancel()
	if done != nil {
		select {
		case <-done:
		case <-time.After(4 * time.Second):
		}
	}
	a.mu.Lock()
	a.state.Running = false
	a.state.Busy = false
	a.state.Status = "已停止"
	a.recoveryAttempt = 0
	a.mu.Unlock()
	a.emitState()
	return nil
}

func (a *App) scanEngineStdout(r io.Reader, token uint64) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 512*1024)
	for scanner.Scan() {
		var event EngineEvent
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			a.mu.Lock()
			if token == a.retryToken {
				a.appendLogLocked("Engine 输出无法解析：" + string(scanner.Bytes()))
			}
			a.mu.Unlock()
			continue
		}
		a.handleEngineEvent(event, token)
	}
	if err := scanner.Err(); err != nil {
		a.mu.Lock()
		if token == a.retryToken {
			a.appendLogLocked("Engine 输出读取失败：" + err.Error())
		}
		a.mu.Unlock()
		a.emitState()
	}
}

func (a *App) scanEngineStderr(r io.Reader, token uint64) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 32*1024), 256*1024)
	for scanner.Scan() {
		text := strings.TrimSpace(scanner.Text())
		if text == "" {
			continue
		}
		a.mu.Lock()
		if token == a.retryToken {
			a.appendLogLocked("Engine: " + text)
		}
		a.mu.Unlock()
	}
}

// measure fills in the rates since the previous report. Counters start again
// with a new Session or line.
func (e *EngineEvent) measure(last EngineEvent, passed time.Duration) {
	if e.Kind != "stats" || (last.Kind != "stats" && last.Kind != "listening") || passed < 200*time.Millisecond {
		return
	}
	per := func(now, before float64) float64 { return max(0, now-before) / passed.Seconds() }
	e.DownRate, e.UpRate = per(float64(e.Received), float64(last.Received)), per(float64(e.Sent), float64(last.Sent))
	for i := range e.PathStats {
		p := &e.PathStats[i]
		for _, old := range last.PathStats {
			if old.ID == p.ID {
				p.DownRate, p.UpRate = per(float64(p.Received), float64(old.Received)), per(float64(p.Sent), float64(old.Sent))
			}
		}
	}
}

func (a *App) handleEngineEvent(event EngineEvent, token uint64) {
	now := time.Now()
	a.mu.Lock()
	if token != a.retryToken {
		a.mu.Unlock()
		return
	}
	if event.Message != "" {
		a.appendLogLocked(event.Message)
	}
	switch event.Kind {
	case "connecting":
		a.state.Running, a.state.Busy = false, true
		a.state.Status = "正在建立隧道"
		a.state.Event = event
	case "listening", "stats":
		a.recoveryAttempt = 0
		a.state.Running, a.state.Busy = true, false
		a.state.Status = fmt.Sprintf("运行中 · %d/%d 条线路", event.Paths, len(event.PathStats))
		a.state.Problem = ""
		event.measure(a.state.Event, now.Sub(a.eventAt))
		a.state.Event, a.eventAt = event, now
	case "reconnecting":
		a.state.Running, a.state.Busy = false, true
		a.state.Status = "隧道重连中"
		if event.RetryAfterSeconds > 0 {
			a.state.Status = fmt.Sprintf("隧道重连中 · %d 秒后重试", event.RetryAfterSeconds)
		}
		a.state.Problem = event.Message
		a.state.Event.Entries, a.state.Event.PathStats = event.Entries, nil
	case "config_applied":
		a.state.Event.Entries = event.Entries
	case "config_rejected", "error":
		a.state.Problem = event.Message
	}
	a.mu.Unlock()
	a.emitState()
}

func (a *App) waitEngine(cmd *exec.Cmd, ctx context.Context, cancel context.CancelFunc, done chan struct{}, token uint64) {
	err := cmd.Wait()
	wasCancelled := ctx.Err() != nil
	cancel()
	close(done)

	a.mu.Lock()
	if a.engineDone == done {
		a.engineInput = nil
		a.engineCancel = nil
		a.engineDone = nil
		a.enginePID = 0
	}
	if token != a.retryToken {
		a.mu.Unlock()
		return
	}
	desired := a.settings.DesiredRunning
	recoverable := desired && (a.settings.BackgroundResident || a.settings.RemoteEnabled)
	recoveryAttempt := a.recoveryAttempt
	if wasCancelled || !desired {
		a.state.Running = false
		a.state.Busy = false
		a.state.Status = "已停止"
		a.mu.Unlock()
		a.emitState()
		return
	}
	a.state.Running = false
	a.state.Busy = false
	message := "Engine 已意外退出"
	if err != nil {
		message += "：" + err.Error()
	}
	a.state.Problem = message
	a.appendLogLocked(message)
	a.mu.Unlock()
	a.emitState()

	if recoverable {
		a.scheduleRecovery(token, recoveryAttempt)
	} else {
		a.mu.Lock()
		a.settings.DesiredRunning = false
		a.state.DesiredRunning = false
		_ = saveSettings(a.settings)
		a.mu.Unlock()
		a.emitState()
	}
}

func (a *App) scheduleRecovery(token uint64, attempt int) {
	if attempt >= len(backgroundRecoveryDelays) {
		a.mu.Lock()
		if token == a.retryToken {
			a.settings.DesiredRunning = false
			a.state.DesiredRunning = false
			a.state.Busy = false
			a.state.Status = "自动恢复失败"
			a.appendLogLocked("后台自动恢复已达到 5 次上限；等待手动启动")
			_ = saveSettings(a.settings)
		}
		a.mu.Unlock()
		a.emitState()
		return
	}
	delay := backgroundRecoveryDelays[attempt]
	a.mu.Lock()
	if token != a.retryToken || !a.settings.DesiredRunning {
		a.mu.Unlock()
		return
	}
	a.state.Busy = true
	a.state.Status = fmt.Sprintf("%d 秒后自动恢复 · 第 %d 次", int(delay/time.Second), attempt+1)
	a.mu.Unlock()
	a.emitState()
	go func() {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		<-timer.C
		a.mu.Lock()
		valid := token == a.retryToken && a.settings.DesiredRunning && a.engineCancel == nil
		if valid {
			a.state.Busy = false
		}
		a.mu.Unlock()
		if !valid {
			return
		}
		if err := a.startEngine(true, attempt+1); err != nil {
			a.mu.Lock()
			if token == a.retryToken {
				a.state.Busy = false
				a.state.Problem = err.Error()
				a.appendLogLocked("自动恢复失败：" + err.Error())
			}
			a.mu.Unlock()
			a.emitState()
			a.scheduleRecovery(token, attempt+1)
		}
	}()
}
