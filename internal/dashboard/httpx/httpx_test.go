package httpx

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// L2: a client trickling its request body is cut off after the body
// deadline; once the body is consumed the deadline no longer applies (slow
// handlers and long responses keep working).
func TestBodyDeadline(t *testing.T) {
	type result struct {
		err       error
		cancelled bool
	}
	res := make(chan result, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		BodyDeadline(w, r, 300*time.Millisecond)
		_, err := io.ReadAll(r.Body)
		if err == nil {
			// Body done: wait past the deadline, the request must stay alive.
			time.Sleep(600 * time.Millisecond)
		}
		res <- result{err: err, cancelled: r.Context().Err() != nil}
		if err == nil {
			_, _ = w.Write([]byte("ok"))
		}
	}))
	defer srv.Close()

	// Slow client: announces 100 bytes, sends 1 byte every 100 ms.
	conn, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = conn.Write([]byte("POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 100\r\n\r\n"))
	start := time.Now()
	go func() {
		for i := 0; i < 100; i++ {
			if _, err := conn.Write([]byte("a")); err != nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	}()
	select {
	case r := <-res:
		if r.err == nil {
			t.Fatal("trickled body was read completely")
		}
		if d := time.Since(start); d > 2*time.Second {
			t.Fatalf("cut off after %s", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("slow body not cut off")
	}

	// Normal client: full body at once, handler outlives the deadline.
	resp, err := http.Post(srv.URL, "text/plain", strings.NewReader("hello"))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(bufio.NewReader(resp.Body))
	resp.Body.Close()
	r := <-res
	if r.err != nil || r.cancelled || string(b) != "ok" {
		t.Fatalf("normal request: err=%v cancelled=%v body=%q", r.err, r.cancelled, b)
	}
}
