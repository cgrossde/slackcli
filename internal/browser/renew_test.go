package browser

import (
	"testing"
	"time"
)

func TestCookieRenewed(t *testing.T) {
	now := time.Now()
	tests := []struct {
		name     string
		previous BrowserCookie
		current  BrowserCookie
		want     bool
	}{
		{name: "first dbd", current: BrowserCookie{Value: "new"}, want: true},
		{name: "new value", previous: BrowserCookie{Value: "old", ExpiresAt: now}, current: BrowserCookie{Value: "new", ExpiresAt: now}, want: true},
		{name: "extended expiry", previous: BrowserCookie{Value: "same", ExpiresAt: now}, current: BrowserCookie{Value: "same", ExpiresAt: now.Add(time.Minute)}, want: true},
		{name: "unchanged", previous: BrowserCookie{Value: "same", ExpiresAt: now}, current: BrowserCookie{Value: "same", ExpiresAt: now}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := cookieRenewed(tt.previous, tt.current); got != tt.want {
				t.Fatalf("cookieRenewed() = %t, want %t", got, tt.want)
			}
		})
	}
}
