package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The camera tells itself by its page; another web server on the network
// is not taken for it.
func TestIsCamera(t *testing.T) {
	for page, want := range map[string]bool{
		"<!DOCTYPE html><html><head><title>OpenQiara</title>": true,
		"<!DOCTYPE html><title>Freebox OS</title>":            false,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(page)) }))
		got := isCamera(context.Background(), srv.Client(), strings.TrimPrefix(srv.URL, "http://"))
		srv.Close()
		if got != want {
			t.Errorf("%q: %v, want %v", page, got, want)
		}
	}
}
