//go:build !web

package main

import (
	"errors"
	"testing"
)

func TestOpenExternalURLPreservesBrowserAddress(t *testing.T) {
	for _, address := range []string{
		"https://m.zhipin.com/zhaopin/2dc68b8be442fae01nVy0tS6Fw~~/",
		"https://www.zhipin.com/zhaopin/ff4f82d6268024321HN73Ny8GQ~~/",
		"http://127.0.0.1:8080/jobs~/view(a);b?q=some%20words&tab=1#results~",
	} {
		var got string
		if err := openExternalURL(address, func(u string) error { got = u; return nil }); err != nil || got != address {
			t.Errorf("open %q: got %q, err = %v", address, got, err)
		}
	}
}

func TestOpenExternalURLRejectsInvalidAddresses(t *testing.T) {
	for _, address := range []string{
		"", "//example.test/~~/", "https:example.test", "https://:8080/", "https://example.test/%zz",
		"file:///tmp/test.html", "javascript:void(0)", "https://user:password@example.test/", "https://example.test/\x00",
	} {
		if err := openExternalURL(address, func(string) error {
			t.Errorf("invalid address %q reached the browser launcher", address)
			return nil
		}); err == nil {
			t.Errorf("invalid address %q was accepted", address)
		}
	}
}

func TestOpenExternalURLReportsLaunchFailure(t *testing.T) {
	cause := errors.New("no default browser")
	err := openExternalURL("https://example.test/~~/", func(string) error { return cause })
	if !errors.Is(err, cause) {
		t.Fatalf("open error = %v, want %v", err, cause)
	}
}
