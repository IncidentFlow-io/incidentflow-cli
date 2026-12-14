// Command bench measures the built CLI against a real Platform API.
//
//	INCIDENTFLOW_API_URL=http://localhost:8000 INCIDENTFLOW_API_TOKEN=... \
//	  go run ./tests/bench -bin ./bin/incidentflow -incident <id> -investigation <id>
//
// Every command runs in a new process, as scripts and agents run it. A local
// proxy counts the HTTP requests, their time and the bytes of the responses, so
// the time of the CLI itself is reported apart from the API. It only reads.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"
)

type meter struct {
	mu       sync.Mutex
	requests int
	spent    time.Duration
	bytes    int
}

type countingWriter struct {
	http.ResponseWriter
	n int
}

func (w *countingWriter) Write(b []byte) (int, error) {
	n, err := w.ResponseWriter.Write(b)
	w.n += n
	return n, err
}

func (m *meter) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, cw := time.Now(), &countingWriter{ResponseWriter: w}
		next.ServeHTTP(cw, r)
		m.mu.Lock()
		defer m.mu.Unlock()
		m.requests++
		m.spent += time.Since(start)
		m.bytes += cw.n
	})
}

func (m *meter) take() (int, time.Duration, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, spent, size := m.requests, m.spent, m.bytes
	m.requests, m.spent, m.bytes = 0, 0, 0
	return n, spent, size
}

func main() {
	bin := flag.String("bin", "./bin/incidentflow", "binary to measure")
	n := flag.Int("n", 50, "runs per command")
	pause := flag.Duration("pause", 300*time.Millisecond, "wait after a command that called the API, to stay below its rate limit")
	incident := flag.String("incident", "", "incident ID for the detail commands")
	investigation := flag.String("investigation", "", "investigation ID for the detail commands")
	flag.Parse()

	target, err := url.Parse(os.Getenv("INCIDENTFLOW_API_URL"))
	if err != nil || target.Host == "" || os.Getenv("INCIDENTFLOW_API_TOKEN") == "" {
		log.Fatal("set INCIDENTFLOW_API_URL and INCIDENTFLOW_API_TOKEN")
	}
	m := &meter{}
	proxy := httptest.NewServer(m.wrap(&httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(target) }}))
	defer proxy.Close()
	home, err := os.MkdirTemp("", "incidentflow-bench")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(home)
	env := append(os.Environ(), "INCIDENTFLOW_API_URL="+proxy.URL, "HOME="+home)

	commands := []string{
		"version", "--help", "schema incident list --compact -o json", "schema -o json",
		"incident list -o json", "incident list --status active --compact -o json", "incident list --count",
	}
	if *incident != "" {
		commands = append(commands, "incident get "+*incident+" -o json", "incident summary "+*incident+" --compact -o json",
			"incident context "+*incident+" -o json", "incident context "+*incident+" --compact -o json")
	}
	if *investigation != "" {
		commands = append(commands, "investigation summary "+*investigation+" --compact -o json")
	}

	fmt.Printf("%d runs per command, times in ms; overhead is the time outside HTTP (P50)\n\n", *n)
	fmt.Println("| Command | P50 | P95 | P99 | Min | Max | Overhead | Requests | Response bytes | Stdout bytes | Retried runs | Errors |")
	fmt.Println("|---|---|---|---|---|---|---|---|---|---|---|---|")
	failed := false
	for _, line := range commands {
		var total, overhead []time.Duration
		failures, retried, requests, response, stdout := 0, 0, 0, 0, 0
		for i := 0; i <= *n; i++ {
			cmd := exec.Command(*bin, strings.Fields(line)...)
			var out, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr, cmd.Env = &out, &stderr, env
			start := time.Now()
			err := cmd.Run()
			d := time.Since(start)
			count, spent, size := m.take()
			if count > 0 {
				time.Sleep(*pause)
			}
			if i == 0 {
				continue // warm-up: file cache and database
			}
			if err != nil {
				if failures == 0 {
					log.Printf("%s: %v %s", line, err, stderr.String())
				}
				failures++
				continue
			}
			total, overhead = append(total, d), append(overhead, d-spent)
			if requests == 0 || count < requests {
				requests = count
			}
			if count > requests {
				retried++ // includes the wait the server asked for
			}
			response, stdout = size, out.Len()
		}
		failed = failed || failures > 0
		if len(total) == 0 {
			fmt.Printf("| `%s` | – | – | – | – | – | – | – | – | – | – | %d |\n", line, failures)
			continue
		}
		slices.Sort(total)
		slices.Sort(overhead)
		shown := line
		for _, id := range []string{*incident, *investigation} {
			if id != "" {
				shown = strings.ReplaceAll(shown, id, "<id>")
			}
		}
		fmt.Printf("| `%s` | %s | %s | %s | %s | %s | %s | %d | %d | %d | %d | %d |\n", shown,
			ms(at(total, 50)), ms(at(total, 95)), ms(at(total, 99)), ms(total[0]), ms(total[len(total)-1]), ms(at(overhead, 50)),
			requests, response, stdout, retried, failures)
	}
	if failed {
		os.Exit(1)
	}
}

// at is the nearest-rank percentile of sorted values.
func at(sorted []time.Duration, percent int) time.Duration {
	return sorted[(len(sorted)*percent+99)/100-1]
}

func ms(d time.Duration) string { return fmt.Sprintf("%.1f", float64(d.Microseconds())/1000) }
