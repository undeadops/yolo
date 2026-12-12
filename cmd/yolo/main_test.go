package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakeLocal answers the first chat call with a read_file tool call, then
// returns final text once it sees the tool result.
func fakeLocal(t *testing.T, sawResult *bool) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(string(body), "hello-from-file") {
			*sawResult = true
			fmt.Fprint(w, `{"id":"2","object":"chat.completion","model":"m","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"done"}}]}`)
			return
		}
		fmt.Fprint(w, `{"id":"1","object":"chat.completion","model":"m","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"testdata/hello.txt\"}"}}]}}]}`)
	}))
}

func TestLocalToolLoop(t *testing.T) {
	var sawResult bool
	srv := fakeLocal(t, &sawResult)
	defer srv.Close()

	if err := run("local", srv.URL, "m", "read the file"); err != nil {
		t.Fatal(err)
	}
	if !sawResult {
		t.Fatal("tool result never reached the model")
	}
}
