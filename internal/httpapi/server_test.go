package httpapi

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// A stream must outlive ReadTimeout, while an ordinary request that never finishes sending its body is cut off.
func TestServerTimeoutsSpareStreams(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/stream" {
			w.Header().Set("Content-Type", "text/event-stream")
			for i := 0; i < 6; i++ {
				select {
				case <-r.Context().Done():
					return
				case <-time.After(100 * time.Millisecond):
				}
				_, _ = w.Write([]byte("data: tick\n\n"))
				w.(http.Flusher).Flush()
			}
			_, _ = w.Write([]byte("data: done\n\n"))
			return
		}
		buf := make([]byte, 1<<10)
		for {
			if _, err := r.Body.Read(buf); err != nil {
				return
			}
		}
	})
	srv := &http.Server{Handler: handler}
	ConfigureServer(srv)
	srv.ReadTimeout = 250 * time.Millisecond // shrink for the test
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })

	req, _ := http.NewRequest("GET", "http://"+ln.Addr().String()+"/stream", nil)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	sawDone := false
	for sc.Scan() {
		if strings.Contains(sc.Text(), "done") {
			sawDone = true
		}
	}
	if !sawDone {
		t.Fatal("the stream was cut off by ReadTimeout")
	}

	// A slow upload (body never completes) is dropped once ReadTimeout passes.
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = conn.Write([]byte("POST /upload HTTP/1.1\r\nHost: x\r\nContent-Length: 1000000\r\n\r\npartial"))
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	start := time.Now()
	_, _ = conn.Read(make([]byte, 1))
	if time.Since(start) > 3*time.Second {
		t.Fatal("a request that never finished sending was not timed out")
	}
	if srv.MaxHeaderBytes != ServerMaxHeaderBytes || srv.IdleTimeout != ServerIdleTimeout {
		t.Fatal("limits not set")
	}
}
