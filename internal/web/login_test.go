package web

import (
	"net/http/httptest"
	"testing"

	"github.com/caligone/openqiara/internal/config"
)

// TestLoginFromAPhone: what its keyboard and its browser do to a login.
func TestLoginFromAPhone(t *testing.T) {
	s, mux := newTestServerAndMux(t, nil)
	hash, err := config.HashAdminPassword("clé-£§")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.Update(func(c *config.Config) { c.Admin.PasswordHash = hash }); err != nil {
		t.Fatal(err)
	}
	h := s.handler(mux)
	for _, tc := range []struct {
		user, pass string
		want       int
	}{
		{"admin", "clé-£§", 200},
		{"Admin", "clé-£§", 200},
		{" admin ", "clé-£§", 200},
		{"admin", "cl\xe9-\xa3\xa7", 200}, // Latin-1
		{"root", "clé-£§", 401},
		{"", "clé-£§", 401},
		{"admin", "cle-£§", 401},
	} {
		req := httptest.NewRequest("GET", "/api/v1/status", nil)
		req.SetBasicAuth(tc.user, tc.pass)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%q %q = %d, want %d", tc.user, tc.pass, rec.Code, tc.want)
		}
	}
}
