// Package router asks the home's router, over UPnP, for its Internet address
// and to let a UDP port in.
package router

import (
	"bufio"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ErrSilent: no router answered. Many have UPnP turned off.
var ErrSilent = errors.New("router: no answer over UPnP")

// Router is one that answered.
type Router struct {
	local   netip.Addr // this camera's address, as the router sees it
	control string     // the URL orders go to
	service string     // its WAN connection service, e.g. urn:…:WANIPConnection:1
	client  *http.Client
}

var (
	ssdp    = "239.255.255.250:1900" // replaced in tests
	devices = []string{
		"urn:schemas-upnp-org:device:InternetGatewayDevice:1",
		"urn:schemas-upnp-org:device:InternetGatewayDevice:2",
	}
)

const maxAnswer = 256 << 10

// Find looks for the router from local, the camera's address, for 3 s at most.
func Find(ctx context.Context, local netip.Addr) (*Router, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: local.AsSlice()})
	if err != nil {
		return nil, err
	}
	defer func() { _ = c.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = c.SetReadDeadline(time.Now()) })
	defer stop()
	to, err := net.ResolveUDPAddr("udp4", ssdp)
	if err != nil {
		return nil, err
	}
	for range 2 { // UDP: one may get lost
		for _, d := range devices {
			if _, err := fmt.Fprintf(writerTo{c, to}, "M-SEARCH * HTTP/1.1\r\nHOST: %s\r\nMAN: \"ssdp:discover\"\r\nMX: 1\r\nST: %s\r\n\r\n", ssdp, d); err != nil {
				return nil, err
			}
		}
	}
	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	buf := make([]byte, 2048)
	for {
		n, from, err := c.ReadFromUDPAddrPort(buf)
		if err != nil {
			return nil, ErrSilent
		}
		loc := location(buf[:n])
		// The router speaks for itself: not for another host.
		if u, err := url.Parse(loc); err != nil || u.Scheme != "http" || u.Hostname() != from.Addr().Unmap().String() {
			continue
		}
		if r, err := describe(ctx, client, loc); err == nil {
			r.local = local
			return r, nil
		}
	}
}

type writerTo struct {
	c  *net.UDPConn
	to *net.UDPAddr
}

func (w writerTo) Write(b []byte) (int, error) { return w.c.WriteToUDP(b, w.to) }

// location is where an SSDP answer says the router describes itself.
func location(answer []byte) string {
	resp, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(answer)), nil)
	if err != nil {
		return ""
	}
	_ = resp.Body.Close()
	return resp.Header.Get("Location")
}

type device struct {
	Services []struct {
		Type    string `xml:"serviceType"`
		Control string `xml:"controlURL"`
	} `xml:"serviceList>service"`
	Devices []device `xml:"deviceList>device"`
}

// wan finds the service that opens ports, in d or below.
func (d device) wan() (service, control string) {
	for _, s := range d.Services {
		if strings.HasPrefix(s.Type, "urn:schemas-upnp-org:service:WANIPConnection:") ||
			strings.HasPrefix(s.Type, "urn:schemas-upnp-org:service:WANPPPConnection:") {
			return s.Type, s.Control
		}
	}
	for _, sub := range d.Devices {
		if service, control = sub.wan(); service != "" {
			return service, control
		}
	}
	return "", ""
}

func describe(ctx context.Context, client *http.Client, loc string) (*Router, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, loc, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	var root struct {
		Device device `xml:"device"`
	}
	if err := xml.NewDecoder(io.LimitReader(resp.Body, maxAnswer)).Decode(&root); err != nil {
		return nil, err
	}
	service, control := root.Device.wan()
	if service == "" {
		return nil, errors.New("router: no WAN connection service")
	}
	base, err := url.Parse(loc)
	if err != nil {
		return nil, err
	}
	u, err := base.Parse(control)
	if err != nil || u.Hostname() != base.Hostname() {
		return nil, fmt.Errorf("router: control URL %q", control)
	}
	return &Router{control: u.String(), service: service, client: client}, nil
}

// Error is the router's own, by UPnP code.
type Error struct {
	Code int
	Text string
}

func (e *Error) Error() string { return fmt.Sprintf("router: UPnP error %d %s", e.Code, e.Text) }

const onlyPermanent = 725 // the router keeps no lease: a mapping stays until removed

func isCode(err error, codes ...int) bool {
	var e *Error
	return errors.As(err, &e) && slices.Contains(codes, e.Code)
}

// call sends an order, args being name, value, name, value…, and returns the
// answer's fields by name.
func (r *Router) call(ctx context.Context, action string, args ...string) (map[string]string, error) {
	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/"><s:Body>`)
	fmt.Fprintf(&b, `<u:%s xmlns:u="%s">`, action, r.service)
	for i := 0; i+1 < len(args); i += 2 {
		fmt.Fprintf(&b, "<%s>", args[i])
		_ = xml.EscapeText(&b, []byte(args[i+1]))
		fmt.Fprintf(&b, "</%s>", args[i])
	}
	fmt.Fprintf(&b, `</u:%s></s:Body></s:Envelope>`, action)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.control, &b)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", `text/xml; charset="utf-8"`)
	req.Header.Set("SOAPAction", fmt.Sprintf(`"%s#%s"`, r.service, action))
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	fields := leaves(io.LimitReader(resp.Body, maxAnswer))
	if code, err := strconv.Atoi(fields["errorCode"]); err == nil {
		return nil, &Error{Code: code, Text: fields["errorDescription"]}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("router: %s: %s", action, resp.Status)
	}
	return fields, nil
}

// leaves is the text of each element of an XML document, by local name.
func leaves(r io.Reader) map[string]string {
	fields := map[string]string{}
	d, name := xml.NewDecoder(r), ""
	for {
		t, err := d.Token()
		if err != nil {
			return fields
		}
		switch t := t.(type) {
		case xml.StartElement:
			name = t.Name.Local
		case xml.CharData:
			if name != "" {
				fields[name] += strings.TrimSpace(string(t))
			}
		case xml.EndElement:
			name = ""
		}
	}
}

// Address is the home's on the Internet, or in front of it (Shared), as the
// router knows it.
func (r *Router) Address(ctx context.Context) (netip.Addr, error) {
	f, err := r.call(ctx, "GetExternalIPAddress")
	if err != nil {
		return netip.Addr{}, err
	}
	a, err := netip.ParseAddr(f["NewExternalIPAddress"])
	if err == nil && !Shared(a) && !Public(a) { // 0.0.0.0 while it is offline
		err = fmt.Errorf("router: no address yet: %s", a)
	}
	if err != nil {
		return netip.Addr{}, err
	}
	return a, nil
}

var behind = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"), // the provider's (RFC 6598)
	netip.MustParsePrefix("192.0.0.0/24"),  // DS-Lite: no IPv4 of its own (RFC 6333)
}

// Shared tells whether a router's address is itself behind the provider's, or
// another router: nothing from the Internet reaches it.
func Shared(a netip.Addr) bool {
	return a.Is4() && (a.IsPrivate() || slices.ContainsFunc(behind, func(p netip.Prefix) bool { return p.Contains(a) }))
}

// Public tells whether a is an IPv4 address of the Internet.
func Public(a netip.Addr) bool {
	return a.Is4() && a.IsGlobalUnicast() && a.As4()[0] != 0 && !Shared(a)
}

// Open lets the UDP port outside in, to this camera's port inside, for lease.
// Asking again renews it.
func (r *Router) Open(ctx context.Context, outside, inside int, lease time.Duration) error {
	add := func(seconds int) error {
		_, err := r.call(ctx, "AddPortMapping",
			"NewRemoteHost", "", "NewExternalPort", strconv.Itoa(outside), "NewProtocol", "UDP",
			"NewInternalPort", strconv.Itoa(inside), "NewInternalClient", r.local.String(),
			"NewEnabled", "1", "NewPortMappingDescription", "OpenQiara", "NewLeaseDuration", strconv.Itoa(seconds))
		return err
	}
	err := add(int(lease.Seconds()))
	if isCode(err, onlyPermanent) {
		err = add(0)
	}
	return err
}

// Close undoes Open.
func (r *Router) Close(ctx context.Context, outside int) error {
	_, err := r.call(ctx, "DeletePortMapping", "NewRemoteHost", "", "NewExternalPort", strconv.Itoa(outside), "NewProtocol", "UDP")
	return err
}
