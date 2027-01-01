package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestReleaseLimit(t *testing.T) {
	const now = 1800000000
	for _, tc := range []struct {
		name                       string
		code                       int
		remain, reset, retry, body string
		expected                   int64
	}{
		{"shared IP", 403, "0", "1800000901", "", "", now + 901},
		{"seconds", 429, "", "", "400", "", now + 400},
		{"HTTP date", 429, "", "", time.Unix(now+330, 0).UTC().Format(http.TimeFormat), "", now + 330},
		{"later deadline", 403, "0", "1800000600", "800", "", now + 800},
		{"message only", 403, "", "", "", `{"message":"API rate limit exceeded for 192.0.2.1"}`, 0},
		{"not limited", 403, "19", "", "", `{"message":"forbidden"}`, -1},
		{"service unavailable", 503, "0", "", "", "", -1},
		{"stale clock", 429, "0", "1799999999", "", "", 0},
		{"unbounded wait", 429, "", "", "999999999", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &http.Response{StatusCode: tc.code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(tc.body))}
			r.Header.Set("X-RateLimit-Remaining", tc.remain)
			r.Header.Set("X-RateLimit-Reset", tc.reset)
			r.Header.Set("Retry-After", tc.retry)
			limited := checkReleaseLimit(r, now)
			if tc.expected < 0 {
				if limited != nil {
					t.Fatal("ordinary server error shown as a quota")
				}
				return
			}
			if limited == nil || limited.retryAt != tc.expected || strings.Contains(limited.Error(), "192.0.2.") {
				t.Fatal("wrong limit status", limited)
			}
		})
	}
}
func TestUpdateRetryWindow(t *testing.T) {
	u, root := fakeUpdater(t)
	requests := 0
	retry := time.Now().Add(10 * time.Minute).Unix()
	u.client = &http.Client{Transport: releaseTransport(func(r *http.Request) (*http.Response, error) {
		requests++
		if r.URL.String() != latestURL {
			t.Fatal("unexpected fallback origin")
		}
		h := make(http.Header)
		h.Set("X-RateLimit-Reset", fmt.Sprint(retry))
		h.Set("X-RateLimit-Remaining", "0")
		return &http.Response{StatusCode: 403, Header: h, Body: io.NopCloser(strings.NewReader("192.0.2.1"))}, nil
	})}
	for _, op := range []string{"updateCheck", "updateStatus", "updateAuto"} {
		s := u.run(context.Background(), op)
		if s.State != "limited" || s.RetryAt != retry || s.Checked != 0 || requests != 1 {
			t.Fatalf("%s: %+v, requests %d", op, s, requests)
		}
	}
	b, err := root.ReadFile(settingsName)
	if err != nil || strings.Contains(string(b), "192.0.2.") {
		t.Fatal("stored server error details")
	}
	u.client, _ = fakeServer(t, "")
	if s := u.run(context.Background(), "updateCheck"); s.State != "available" || s.RetryAt != 0 {
		t.Fatalf("manual check after changing networks: %+v", s)
	}
	now := time.Now().Unix()
	if err := saveSettings(root, updateSettings{Failure: "limited", Attempt: now - 400, RetryAt: now - 3}); err != nil {
		t.Fatal(err)
	}
	if s := u.run(context.Background(), "updateAuto"); s.State != "ready" || s.RetryAt != 0 {
		t.Fatal("no recovery after quota reset", s)
	}
}
