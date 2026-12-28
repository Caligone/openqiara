package main

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// Without a card the page still gets a list: null would stop it before it
// says that no card was found.
func TestCardsIsAlwaysAList(t *testing.T) {
	w := httptest.NewRecorder()
	(&server{}).handleCards(w, httptest.NewRequest("POST", "/api/cards", nil))
	if got := w.Body.String(); !strings.HasPrefix(got, "[") {
		t.Errorf("got %q, want a list", got)
	}
}
