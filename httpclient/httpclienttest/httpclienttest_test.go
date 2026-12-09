package httpclienttest_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei/httpclient"
	"github.com/ifzenelse-team/gosei/httpclient/httpclienttest"
)

func call(t *testing.T, c *httpclient.Client, method, target, body string) (int, string) {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, target, r)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Test", "yes")
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func TestScriptedAnswersAndRecordedRequests(t *testing.T) {
	remote := httpclienttest.New(t)
	remote.On("POST /notifications/{slug}",
		httpclienttest.JSON(http.StatusAccepted, map[string]string{"id": "n-1"}),
		httpclienttest.Status(http.StatusConflict))
	client := httpclient.New("notifier", httpclient.Config{BaseURL: remote.URL, MaxAttempts: 1})

	if status, body := call(t, client, http.MethodPost, "/notifications/welcome?lang=en", `{"to":"a@b.c"}`); status != http.StatusAccepted || body != `{"id":"n-1"}` {
		t.Errorf("first answer: %d %s", status, body)
	}
	for range 2 { // the last answer repeats
		if status, _ := call(t, client, http.MethodPost, "/notifications/welcome", "{}"); status != http.StatusConflict {
			t.Errorf("later answer: %d", status)
		}
	}
	if status, body := call(t, client, http.MethodGet, "/unknown", ""); status != http.StatusNotFound {
		t.Errorf("an unscripted request: %d %s", status, body)
	}

	sent := remote.Requests()
	if len(sent) != 4 {
		t.Fatalf("%d requests recorded, want 4 (the unscripted one included)", len(sent))
	}
	first := sent[0]
	if first.Method != http.MethodPost || first.Path != "/notifications/welcome" || first.Query != "lang=en" || first.Header.Get("X-Test") != "yes" {
		t.Errorf("recorded %+v", first)
	}
	var body struct{ To string }
	first.JSON(t, &body)
	if body.To != "a@b.c" {
		t.Errorf("body %s", first.Body)
	}
	if sent[3].Path != "/unknown" {
		t.Errorf("the unscripted request: %+v", sent[3])
	}

	// Scripting a pattern again starts its answers over.
	remote.On("POST /notifications/{slug}", httpclienttest.Status(http.StatusTeapot))
	if status, _ := call(t, client, http.MethodPost, "/notifications/welcome", "{}"); status != http.StatusTeapot {
		t.Errorf("after scripting again: %d", status)
	}
}

func TestAnswersByRequest(t *testing.T) {
	remote := httpclienttest.New(t)
	seen := map[string]bool{}
	remote.OnFunc("POST /send/{slug}", func(r httpclienttest.Request) httpclienttest.Response {
		var body struct{ Key string }
		_ = json.Unmarshal(r.Body, &body)
		if seen[body.Key] {
			return httpclienttest.Status(http.StatusConflict)
		}
		seen[body.Key] = true
		return httpclienttest.JSON(http.StatusAccepted, map[string]string{"slug": r.PathValue("slug")})
	})
	client := httpclient.New("notifier", httpclient.Config{BaseURL: remote.URL, MaxAttempts: 1})

	// The answers depend on the request, in whatever order the calls come.
	for _, c := range []struct {
		key    string
		status int
		body   string
	}{
		{"b", http.StatusAccepted, `{"slug":"welcome"}`},
		{"a", http.StatusAccepted, `{"slug":"welcome"}`},
		{"b", http.StatusConflict, ""},
		{"a", http.StatusConflict, ""},
	} {
		if status, body := call(t, client, http.MethodPost, "/send/welcome", `{"key":"`+c.key+`"}`); status != c.status || body != c.body {
			t.Errorf("key %s: %d %s, want %d %s", c.key, status, body, c.status, c.body)
		}
	}
	if n := len(remote.Requests()); n != 4 {
		t.Errorf("%d requests recorded, want 4", n)
	}

	// Scripting the pattern with On replaces the function.
	remote.On("POST /send/{slug}", httpclienttest.Status(http.StatusTeapot))
	if status, _ := call(t, client, http.MethodPost, "/send/welcome", `{"key":"c"}`); status != http.StatusTeapot {
		t.Errorf("after On: %d", status)
	}
}

func TestWaitForRequestsMadeInTheBackground(t *testing.T) {
	remote := httpclienttest.New(t)
	remote.On("GET /ping")
	client := httpclient.New("remote", remote.Config())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 3 {
			time.Sleep(20 * time.Millisecond)
			res, err := client.Get("/ping")
			if err == nil {
				_ = res.Body.Close()
			}
		}
	}()
	if got := remote.Wait(t, 3); len(got) < 3 {
		t.Errorf("Wait returned %d requests", len(got))
	}
	<-done
}

func TestDelayEndsWhenTheClientGivesUp(t *testing.T) {
	remote := httpclienttest.New(t)
	remote.On("GET /slow", httpclienttest.Response{Delay: time.Minute})
	client := httpclient.New("remote", httpclient.Config{BaseURL: remote.URL, Timeout: 100 * time.Millisecond})
	started := time.Now()
	if _, err := client.Get("/slow"); err == nil {
		t.Fatal("a call held back for a minute did not time out")
	}
	if took := time.Since(started); took > 5*time.Second {
		t.Errorf("took %v", took)
	}
}
