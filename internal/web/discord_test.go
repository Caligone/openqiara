package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestUpdateDiscord(t *testing.T) {
	h, store := mqttTestServer(t)
	put := func(body string) (int, string) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/config/discord", strings.NewReader(body)))
		return rec.Code, rec.Body.String()
	}
	const id = "123456789012345678"
	for _, bad := range []string{
		`{"enabled":true}`,
		`{"enabled":true,"token":"abc"}`,
		`{"channel_id":"#alarme"}`,
		`{"allowed_users":["pseudo"]}`,
		`{"token":"a b"}`,
		`{"events":"some"}`,
		`nope`,
	} {
		if code, _ := put(bad); code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", bad, code)
		}
	}
	if store.Get().Discord.Enabled {
		t.Fatal("a refused config was saved")
	}
	code, body := put(`{"enabled":true,"token":"s3cret","channel_id":"` + id + `","allowed_users":["` + id + `"]}`)
	if code != http.StatusOK || !strings.Contains(body, `"reboot_required":true`) {
		t.Fatalf("%d %s", code, body)
	}
	// What a client reads back can be written as is; the rest stays.
	if code, body := put(`{"token":"********","allow_disarm":true}`); code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
	if d := store.Get().Discord; d.Token != "s3cret" || !d.AllowDisarm || !d.Enabled || len(d.AllowedUsers) != 1 {
		t.Errorf("stored %+v", d)
	}
	for _, path := range []string{"/api/v1/config", "/api/v1/config/discord"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if b := rec.Body.String(); rec.Code != http.StatusOK || strings.Contains(b, "s3cret") || !strings.Contains(b, id) {
			t.Errorf("GET %s: %d %s", path, rec.Code, b)
		}
	}
}
