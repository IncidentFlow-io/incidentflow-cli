package e2e

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func parallel(t *testing.T, n int, f func(i int) result) []result {
	t.Helper()
	out := make([]result, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() { defer wg.Done(); out[i] = f(i) }()
	}
	wg.Wait()
	return out
}

func allOK(t *testing.T, rs []result) {
	t.Helper()
	for i, r := range rs {
		if r.code != 0 {
			t.Errorf("process %d: exit %d, stderr %s", i, r.code, r.stderr)
			continue
		}
		oneJSON(t, r.stdout)
	}
}

func TestParallelReadsWithValidSession(t *testing.T) {
	for _, n := range []int{10, 20} {
		api := newSessionAPI(t)
		e := newEnv(t)
		e.saveProfile(t, "default", api.URL, api.access, api.refresh)
		allOK(t, parallel(t, n, func(int) result { return e.run(t, "whoami", "-o", "json") }))
		if got := len(api.requests()); got != n {
			t.Errorf("%d processes made %d requests", n, got)
		}
	}
}

func TestParallelProcessesRefreshAnExpiredSessionOnce(t *testing.T) {
	for _, n := range []int{10, 20} {
		api := newSessionAPI(t)
		api.refreshDelay = 100 * time.Millisecond
		e := newEnv(t)
		path := e.saveProfile(t, "default", api.URL, "stale-access-token", api.refresh)
		allOK(t, parallel(t, n, func(int) result { return e.run(t, "whoami", "-o", "json") }))
		if got := api.count("/api/v1/auth/refresh"); got != 1 {
			t.Errorf("%d processes refreshed %d times", n, got)
		}
		b, _ := os.ReadFile(path)
		if !strings.Contains(string(b), "access-token-1") || !strings.Contains(string(b), "refresh-token-1") {
			t.Errorf("config does not hold the rotated pair:\n%s", b)
		}
	}
}

// A process killed while it holds the lock must not block the next one. The
// server had not answered, so the stored refresh token is still the last one.
func TestLockIsReleasedWhenTheHolderDies(t *testing.T) {
	reached := make(chan struct{}, 1)
	hang := make(chan struct{})
	var once sync.Once
	api := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/auth/refresh" {
			first := false
			once.Do(func() { first = true })
			if first {
				reached <- struct{}{}
				<-hang
				return
			}
			reply(200, `{"tokens":{"access_token":"good-access-token","refresh_token":"good-refresh-token"}}`)(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer good-access-token" {
			reply(401, `{"code":"token_expired","message":"expired"}`)(w, r)
			return
		}
		reply(200, `{"user":{"email":"me@example.test"}}`)(w, r)
	})
	defer close(hang)
	e := newEnv(t)
	e.saveProfile(t, "default", api.URL, "stale-access-token", "refresh-token-0")

	victim := e.command("whoami")
	if err := victim.Start(); err != nil {
		t.Fatal(err)
	}
	<-reached
	_ = victim.Process.Kill()
	_ = victim.Wait()

	start := time.Now()
	r := e.run(t, "whoami", "-o", "json")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("waited %s for a dead process", d)
	}
}

// Ctrl+C during a refresh must not lose the pair the server already rotated.
func TestInterruptDuringRefreshKeepsTheSession(t *testing.T) {
	api := newSessionAPI(t)
	api.refreshDelay = 700 * time.Millisecond
	e := newEnv(t)
	path := e.saveProfile(t, "default", api.URL, "stale-access-token", api.refresh)

	cmd := e.command("whoami", "-o", "json")
	done := make(chan result, 1)
	wait := begin(t, cmd)
	go func() { done <- wait() }()
	for api.count("/api/v1/auth/refresh") == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	_ = cmd.Process.Signal(os.Interrupt)
	r := <-done
	if r.code != 130 {
		t.Errorf("exit %d, want 130 (stderr %s)", r.code, r.stderr)
	}
	b, _ := os.ReadFile(path)
	if !strings.Contains(string(b), "refresh-token-1") {
		t.Errorf("rotated pair lost:\n%s", b)
	}
	if r := e.run(t, "whoami", "-o", "json"); r.code != 0 {
		t.Errorf("session lost: %s", r.stderr)
	}
}

// Profiles have separate locks: a stuck refresh in one does not delay another.
func TestProfilesDoNotBlockEachOther(t *testing.T) {
	e := newEnv(t)
	slow, fast := newSessionAPI(t), newSessionAPI(t)
	slow.refreshDelay = 2 * time.Second
	e.saveProfile(t, "slow", slow.URL, "stale-access-token", slow.refresh)
	e.saveProfile(t, "fast", fast.URL, "stale-access-token", fast.refresh)

	done := make(chan result, 1)
	go func() { done <- e.run(t, "--profile", "slow", "whoami", "-o", "json") }()
	for slow.count("/api/v1/auth/refresh") == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	start := time.Now()
	r := e.run(t, "--profile", "fast", "whoami", "-o", "json")
	if d := time.Since(start); r.code != 0 || d > 1500*time.Millisecond {
		t.Errorf("fast profile: exit %d after %s: %s", r.code, d, r.stderr)
	}
	if r := <-done; r.code != 0 {
		t.Errorf("slow profile: %s", r.stderr)
	}
}

func TestLockHeldByAnotherProcessTimesOut(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no shell")
	}
	api := newSessionAPI(t)
	e := newEnv(t)
	path := e.saveProfile(t, "default", api.URL, "stale-access-token", api.refresh)
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	r := e.run(t, "whoami", "--timeout", "500ms", "-o", "json")
	if r.code != 9 {
		t.Errorf("exit %d, want 9: %s", r.code, r.stderr)
	}
	if api.count("/api/v1/auth/refresh") != 0 {
		t.Error("refreshed without the lock")
	}
}

func TestRateLimitIsRetriedThenReported(t *testing.T) {
	var mu sync.Mutex
	limited := map[string]bool{}
	api := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Authorization")
		mu.Lock()
		first := !limited[key]
		limited[key] = true
		mu.Unlock()
		if first {
			w.Header().Set("Retry-After", "1")
			reply(429, `{"code":"rate_limited","message":"Rate limit exceeded"}`)(w, r)
			return
		}
		reply(200, `{"user":{"email":"me@example.test"}}`)(w, r)
	})
	e := newEnv(t)
	allOK(t, parallel(t, 10, func(i int) result {
		return e.with("INCIDENTFLOW_API_URL="+api.URL, fmt.Sprintf("INCIDENTFLOW_TOKEN=token-number-%d", i)).
			run(t, "whoami", "-o", "json")
	}))

	long := newAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "120")
		reply(429, `{"code":"rate_limited","message":"Rate limit exceeded","request_id":"req-9"}`)(w, r)
	})
	r := e.with("INCIDENTFLOW_API_URL="+long.URL, "INCIDENTFLOW_TOKEN=token-number-0").run(t, "whoami", "-o", "json")
	body := errorOf(t, r)
	if r.code != 7 || body["code"] != "rate_limited" || fmt.Sprint(body["retry_after"]) != "120" || body["retryable"] != true {
		t.Errorf("exit %d, error %v", r.code, body)
	}
	if n := len(long.requests()); n != 1 {
		t.Errorf("a long Retry-After must not be waited out: %d requests", n)
	}
}
