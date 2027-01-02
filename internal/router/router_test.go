package router

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

var local = netip.MustParseAddr("127.0.0.1")

// box is a router: what it was asked, and how it takes AddPortMapping.
type box struct {
	calls   []string
	address string                // 203.0.113.7 without
	add     func(body string) int // a UPnP error code, 0 for none
}

const description = `<?xml version="1.0"?><root xmlns="urn:schemas-upnp-org:device-1-0"><device>
<deviceType>urn:schemas-upnp-org:device:InternetGatewayDevice:1</deviceType>
<serviceList><service><serviceType>urn:schemas-upnp-org:service:Layer3Forwarding:1</serviceType><controlURL>/l3</controlURL></service></serviceList>
<deviceList><device><deviceList><device><serviceList>
<service><serviceType>urn:schemas-upnp-org:service:WANIPConnection:1</serviceType><controlURL>/ctl</controlURL></service>
</serviceList></device></deviceList></device></deviceList></device></root>`

func (b *box) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/desc.xml" {
		_, _ = io.WriteString(w, description)
		return
	}
	body, _ := io.ReadAll(r.Body)
	_, action, _ := strings.Cut(strings.Trim(r.Header.Get("SOAPAction"), `"`), "#")
	b.calls = append(b.calls, action)
	code := 0
	if action == "AddPortMapping" && b.add != nil {
		code = b.add(string(body))
	}
	if code != 0 {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = fmt.Fprintf(w, `<s:Envelope xmlns:s="x"><s:Body><s:Fault><detail><UPnPError><errorCode>%d</errorCode><errorDescription>no</errorDescription></UPnPError></detail></s:Fault></s:Body></s:Envelope>`, code)
		return
	}
	_, _ = io.WriteString(w, `<s:Envelope xmlns:s="x"><s:Body><u:R xmlns:u="y"><NewExternalIPAddress>`+cmp.Or(b.address, "203.0.113.7")+`</NewExternalIPAddress></u:R></s:Body></s:Envelope>`)
}

// serve starts b, found at the addresses loc makes of its own.
func serve(t *testing.T, b *box, loc func(url string) string) {
	t.Helper()
	srv := httptest.NewServer(b)
	t.Cleanup(srv.Close)
	c, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	defer func(s string) { t.Cleanup(func() { ssdp = s }) }(ssdp)
	ssdp = c.LocalAddr().String()
	go func() {
		buf := make([]byte, 2048)
		for {
			_, from, err := c.ReadFrom(buf)
			if err != nil {
				return
			}
			_, _ = c.WriteTo([]byte("HTTP/1.1 200 OK\r\nLOCATION: "+loc(srv.URL)+"\r\n\r\n"), from)
		}
	}()
}

func TestRouter(t *testing.T) {
	b := &box{}
	serve(t, b, func(u string) string { return u + "/desc.xml" })
	ctx := context.Background()
	r, err := Find(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	if a, err := r.Address(ctx); err != nil || a.String() != "203.0.113.7" {
		t.Errorf("address %v %v", a, err)
	}
	for _, none := range []string{"0.0.0.0", "127.0.0.1", "169.254.1.1", "2001:db8::1", "x"} {
		b.address = none
		if a, err := r.Address(ctx); err == nil {
			t.Errorf("%s taken for the home's address: %v", none, a)
		}
	}
	b.add = func(body string) int {
		for _, want := range []string{"<NewExternalPort>20820</NewExternalPort>", "<NewInternalPort>51820</NewInternalPort>",
			"<NewInternalClient>127.0.0.1</NewInternalClient>", "<NewProtocol>UDP</NewProtocol>", "<NewLeaseDuration>3600</NewLeaseDuration>"} {
			if !strings.Contains(body, want) {
				t.Errorf("no %s in %s", want, body)
			}
		}
		return 0
	}
	if err := r.Open(ctx, 20820, 51820, time.Hour); err != nil {
		t.Error(err)
	}
	// No lease on this one: a permanent mapping.
	b.add = func(body string) int {
		if strings.Contains(body, "<NewLeaseDuration>0<") {
			return 0
		}
		return onlyPermanent
	}
	if err := r.Open(ctx, 51820, 51820, time.Hour); err != nil {
		t.Error(err)
	}
	b.add = func(string) int { return 718 } // taken
	var e *Error
	if err := r.Open(ctx, 51820, 51820, time.Hour); !errors.As(err, &e) || e.Code != 718 {
		t.Errorf("refused: %v", err)
	}
	if err := r.Close(ctx, 51820); err != nil || b.calls[len(b.calls)-1] != "DeletePortMapping" {
		t.Errorf("close: %v %v", err, b.calls)
	}
}

// TestFindRefusesAnother: an answer that sends the camera to another host is
// not a router's.
func TestFindRefusesAnother(t *testing.T) {
	serve(t, &box{}, func(string) string { return "http://192.0.2.9/desc.xml" })
	if r, err := Find(context.Background(), local); !errors.Is(err, ErrSilent) {
		t.Errorf("found %+v %v", r, err)
	}
}

func TestShared(t *testing.T) {
	for a, want := range map[string]bool{"100.70.1.2": true, "192.168.1.2": true, "10.0.0.1": true, "192.0.0.2": true, "203.0.113.7": false, "100.128.0.1": false, "0.0.0.0": false} {
		if got := Shared(netip.MustParseAddr(a)); got != want {
			t.Errorf("Shared(%s) = %v", a, got)
		}
	}
}
