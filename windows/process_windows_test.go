//go:build windows

package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// The first run starts itself again as a Desk, which starts an engine stand-in.
// Killing that Desk must end the stand-in too.
func TestEngineEndsWhenDeskIsKilled(t *testing.T) {
	if os.Getenv("DESK_TEST_CHILD") != "" {
		engine := exec.Command("ping", "-n", "60", "127.0.0.1")
		prepareEngineCommand(engine)
		if err := engine.Start(); err != nil {
			t.Fatal(err)
		}
		if err := tieEngineToDesk(engine); err != nil {
			t.Fatal(err)
		}
		fmt.Printf("\nengine=%d\n", engine.Process.Pid)
		time.Sleep(time.Minute)
		return
	}
	desk := exec.Command(os.Args[0], "-test.run=^TestEngineEndsWhenDeskIsKilled$", "-test.v")
	desk.Env = append(os.Environ(), "DESK_TEST_CHILD=1")
	out, err := desk.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = desk.Start(); err != nil {
		t.Fatal(err)
	}
	pid := 0
	for scan := bufio.NewScanner(out); pid == 0 && scan.Scan(); {
		if v, ok := strings.CutPrefix(scan.Text(), "engine="); ok {
			pid, _ = strconv.Atoi(strings.TrimSpace(v))
		}
	}
	if pid == 0 {
		desk.Process.Kill()
		t.Fatal("no engine was started")
	}
	engine, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(engine)
	if state, _ := windows.WaitForSingleObject(engine, 0); state != uint32(windows.WAIT_TIMEOUT) {
		t.Fatal("the engine ended before the Desk was killed")
	}
	desk.Process.Kill()
	desk.Wait()
	if state, _ := windows.WaitForSingleObject(engine, 5000); state != windows.WAIT_OBJECT_0 {
		t.Fatal("the engine outlived the Desk")
	}
}
