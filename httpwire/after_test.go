package httpwire

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func body(t *testing.T, url string) string {
	t.Helper()
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

// http.afterResponse: the client has its response before the work runs, the
// work runs, and a throw from it is reported without stopping what follows.
func TestAfterResponse(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the server runtime's epoll and io_uring loops are Linux only")
	}
	dir := t.TempDir()
	dex := filepath.Join(dir, "dex")
	if out, err := exec.Command("go", "build", "-o", dex, "..").CombinedOutput(); err != nil {
		t.Fatalf("build dex: %v\n%s", err, out)
	}
	src, _ := filepath.Abs(filepath.Join("testdata", "after.dx"))
	bin := buildServer(t, dex, src, dir)
	for _, mode := range []string{"pool", "inline", "uring"} {
		t.Run(mode, func(t *testing.T) {
			base := "http://" + startServer(t, bin, mode)
			began := time.Now()
			if got := body(t, base+"/work"); got != `{"queued":true}` {
				t.Fatalf("/work answered %q", got)
			}
			if took := time.Since(began); took > 200*time.Millisecond {
				t.Fatalf("the response waited %v for the work after it", took)
			}
			deadline := time.Now().Add(5 * time.Second)
			for body(t, base+"/count") != "1" {
				if time.Now().After(deadline) {
					t.Fatal("the after-response work never ran")
				}
				time.Sleep(20 * time.Millisecond)
			}
			if time.Since(began) < 300*time.Millisecond {
				t.Fatal("the work finished before it could have slept")
			}
			body(t, base+"/failing")
			for body(t, base+"/count") != "2" {
				if time.Now().After(deadline) {
					t.Fatal("work queued after a failing one never ran")
				}
				time.Sleep(20 * time.Millisecond)
			}
		})
	}
}

func TestAfterResponseLogsFailure(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the server runtime is Linux only here")
	}
	dir := t.TempDir()
	dex := filepath.Join(dir, "dex")
	if out, err := exec.Command("go", "build", "-o", dex, "..").CombinedOutput(); err != nil {
		t.Fatalf("build dex: %v\n%s", err, out)
	}
	src, _ := filepath.Abs(filepath.Join("testdata", "after.dx"))
	bin := buildServer(t, dex, src, dir)
	port := freePort(t)
	cmd := exec.Command(bin)
	cmd.Env = append(cmd.Environ(), "MODE=pool", fmt.Sprintf("PORT=%d", port))
	var logs bytes.Buffer
	var mu sync.Mutex
	cmd.Stdout = &lockedWriter{w: &logs, mu: &mu}
	cmd.Stderr = cmd.Stdout
	read := func() string {
		mu.Lock()
		defer mu.Unlock()
		return logs.String()
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	for i := 0; i < 100 && status(t, "GET", base+"/count") != 200; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	body(t, base+"/failing")
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(read(), "[http] afterResponse work failed: after-response failure /failing") {
		if time.Now().After(deadline) {
			t.Fatalf("the failure was not reported:\n%s", read())
		}
		time.Sleep(20 * time.Millisecond)
	}
}
