package cmd

import (
	"os"
	"testing"
	"time"
)

func TestParseCacheRequest(t *testing.T) {
	now := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name         string
		cacheFor     string
		cacheN       string
		wantErr      bool
		wantForTime  *time.Time
		wantAttempts *int
	}{
		{
			name: "both flags unset",
		},
		{
			name:        "duration",
			cacheFor:    "10m",
			wantForTime: ptr(now.Add(10 * time.Minute)),
		},
		{
			name:        "zero duration invalidates",
			cacheFor:    "0",
			wantForTime: ptr(now),
		},
		{
			name:         "attempts",
			cacheN:       "5",
			wantAttempts: ptr(5),
		},
		{
			name:         "zero attempts invalidates",
			cacheN:       "0",
			wantAttempts: ptr(0),
		},
		{
			name:         "both flags",
			cacheFor:     "1h",
			cacheN:       "3",
			wantForTime:  ptr(now.Add(time.Hour)),
			wantAttempts: ptr(3),
		},
		{
			name:     "malformed duration",
			cacheFor: "10 minutes",
			wantErr:  true,
		},
		{
			name:    "malformed attempts",
			cacheN:  "five",
			wantErr: true,
		},
		{
			name:     "negative duration",
			cacheFor: "-1h",
			wantErr:  true,
		},
		{
			name:    "negative attempts",
			cacheN:  "-1",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := parseCacheRequest(tt.cacheFor, tt.cacheN, now)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected an error, got req %+v", req)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			switch {
			case tt.wantForTime == nil && req.forTime != nil:
				t.Errorf("forTime = %v, want unset", *req.forTime)
			case tt.wantForTime != nil && req.forTime == nil:
				t.Errorf("forTime unset, want %v", *tt.wantForTime)
			case tt.wantForTime != nil && !req.forTime.Equal(*tt.wantForTime):
				t.Errorf("forTime = %v, want %v", *req.forTime, *tt.wantForTime)
			}

			switch {
			case tt.wantAttempts == nil && req.forAttempts != nil:
				t.Errorf("forAttempts = %d, want unset", *req.forAttempts)
			case tt.wantAttempts != nil && req.forAttempts == nil:
				t.Errorf("forAttempts unset, want %d", *tt.wantAttempts)
			case tt.wantAttempts != nil && *req.forAttempts != *tt.wantAttempts:
				t.Errorf("forAttempts = %d, want %d", *req.forAttempts, *tt.wantAttempts)
			}
		})
	}
}

func TestResolveCache(t *testing.T) {
	now := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	live := now.Add(10 * time.Minute)
	expired := now.Add(-10 * time.Minute)

	tests := []struct {
		name         string
		cache        cacheEntry
		cacheFor     string
		cacheN       string
		wantNeedAuth bool
		wantNext     cacheEntry
	}{
		{
			name:         "empty cache requires auth",
			wantNeedAuth: true,
		},
		{
			name:         "expired cache requires auth",
			cache:        cacheEntry{ForTime: expired},
			wantNeedAuth: true,
			wantNext:     cacheEntry{ForTime: expired},
		},
		{
			name:         "fresh auth opens a time window",
			cacheFor:     "10m",
			wantNeedAuth: true,
			wantNext:     cacheEntry{ForTime: live},
		},
		{
			name:         "fresh auth opens an attempts window",
			cacheN:       "3",
			wantNeedAuth: true,
			wantNext:     cacheEntry{ForAttempts: 3},
		},
		{
			name:     "live time cache skips auth and is untouched",
			cache:    cacheEntry{ForTime: live},
			wantNext: cacheEntry{ForTime: live},
		},
		{
			// the security fix: re-passing --cache-for must not extend a live
			// window, otherwise a loop keeps one auth alive forever
			name:     "live time cache cannot be extended without auth",
			cache:    cacheEntry{ForTime: live},
			cacheFor: "1h",
			wantNext: cacheEntry{ForTime: live},
		},
		{
			name:     "live time cache can be shortened without auth",
			cache:    cacheEntry{ForTime: live},
			cacheFor: "1m",
			wantNext: cacheEntry{ForTime: now.Add(time.Minute)},
		},
		{
			name:     "live time cache can be invalidated without auth",
			cache:    cacheEntry{ForTime: live},
			cacheFor: "0",
			wantNext: cacheEntry{ForTime: now},
		},
		{
			name:     "live time cache cannot gain attempts without auth",
			cache:    cacheEntry{ForTime: live},
			cacheN:   "5",
			wantNext: cacheEntry{ForTime: live},
		},
		{
			name:     "attempts cache is consumed",
			cache:    cacheEntry{ForAttempts: 3},
			wantNext: cacheEntry{ForAttempts: 2},
		},
		{
			name:     "last attempt is consumed",
			cache:    cacheEntry{ForAttempts: 1},
			wantNext: cacheEntry{ForAttempts: 0},
		},
		{
			name:     "attempts cache cannot be extended without auth",
			cache:    cacheEntry{ForAttempts: 3},
			cacheN:   "5",
			wantNext: cacheEntry{ForAttempts: 2},
		},
		{
			name:     "attempts cache can be invalidated without auth",
			cache:    cacheEntry{ForAttempts: 3},
			cacheN:   "0",
			wantNext: cacheEntry{ForAttempts: 0},
		},
		{
			name:     "expired time window does not restart while attempts remain",
			cache:    cacheEntry{ForTime: expired, ForAttempts: 2},
			cacheFor: "1h",
			wantNext: cacheEntry{ForTime: expired, ForAttempts: 1},
		},
		{
			name:         "both windows set on fresh auth",
			cacheFor:     "10m",
			cacheN:       "3",
			wantNeedAuth: true,
			wantNext:     cacheEntry{ForTime: live, ForAttempts: 3},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := parseCacheRequest(tt.cacheFor, tt.cacheN, now)
			if err != nil {
				t.Fatalf("unexpected parse error: %v", err)
			}

			needAuth, next := resolveCache(tt.cache, req, now, "")
			if needAuth != tt.wantNeedAuth {
				t.Errorf("needAuth = %v, want %v", needAuth, tt.wantNeedAuth)
			}
			if !next.sameAs(tt.wantNext) {
				t.Errorf("next = %+v, want %+v", next, tt.wantNext)
			}
		})
	}
}

func TestGetPassword(t *testing.T) {
	t.Run("flag value is used verbatim", func(t *testing.T) {
		got, err := getPassword("s3cret")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "s3cret" {
			t.Errorf("password = %q, want %q", got, "s3cret")
		}
	})

	t.Run("stdin keeps surrounding whitespace", func(t *testing.T) {
		// only the trailing newline is stripped: whitespace can be part of a
		// password, so trimming it would silently store the wrong secret
		got, err := getPasswordFromStdin(t, " pass word \n")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != " pass word " {
			t.Errorf("password = %q, want %q", got, " pass word ")
		}
	})

	t.Run("empty stdin is rejected", func(t *testing.T) {
		if _, err := getPasswordFromStdin(t, "\n"); err == nil {
			t.Error("expected an error for an empty password")
		}
	})
}

// getPasswordFromStdin feeds input to getPassword through a replaced os.Stdin.
func getPasswordFromStdin(t *testing.T, input string) (string, error) {
	t.Helper()

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("failed to create pipe: %v", err)
	}
	defer func() { _ = r.Close() }()

	if _, err := w.WriteString(input); err != nil {
		t.Fatalf("failed to write to pipe: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("failed to close pipe: %v", err)
	}

	orig := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = orig }()

	return getPassword("-")
}

func TestComposeForMsg(t *testing.T) {
	tests := []struct {
		name    string
		service string
		account string
		label   string
		want    string
	}{
		{
			name:    "service only",
			service: "svc",
			want:    "service='svc'",
		},
		{
			name:    "service and account",
			service: "svc",
			account: "acct",
			want:    "service='svc' account='acct'",
		},
		{
			name:    "all fields",
			service: "svc",
			account: "acct",
			label:   "lbl",
			want:    "service='svc' account='acct' label='lbl'",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := composeForMsg(tt.service, tt.account, tt.label)
			if got != tt.want {
				t.Errorf("composeForMsg() = %q, want %q", got, tt.want)
			}
		})
	}
}

func ptr[T any](v T) *T {
	return &v
}
