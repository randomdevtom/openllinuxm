package agent

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/randomdevtom/openllinuxm/internal/llm"
)

// a model stuck calling the same read: the third identical call is blocked, not run
func TestLoopGuard(t *testing.T) {
	var reqs int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&reqs, 1)
		if n > 5 {
			fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"done"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
			return
		}
		fmt.Fprintf(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c%d","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"a.txt\"}"}}]},"finish_reason":"tool_calls"}]}`+"\n\ndata: [DONE]\n\n", n)
	}))
	defer srv.Close()
	dir := t.TempDir()
	a := New(dir)
	a.Srv = &llm.Server{URL: srv.URL, Kind: "openai"}
	var blocked, ran int
	a.Send = func(v any) {
		switch e := v.(type) {
		case Info:
			if strings.HasPrefix(e.Text, "loop:") {
				blocked++
			}
		case ToolStart:
			ran++
		}
	}
	a.Turn(context.Background(), "fix the code in a.txt", false)
	if ran != 2 || blocked != 3 {
		t.Fatalf("ran %d, blocked %d; want 2 and 3", ran, blocked)
	}
}
