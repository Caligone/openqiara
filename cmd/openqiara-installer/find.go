package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"slices"
	"sync"
	"time"
)

// Finding the camera once it is plugged back: openqiara.local fails on
// some networks (Windows without Bonjour, routers that filter multicast)
// or answers slowly. So the installer looks for it two ways at once: the
// name, and every address of the computer's network, the camera telling
// itself by its page's title.

// camPage is what the camera's web page starts with, enough to tell it.
var camPage = []byte("<title>OpenQiara</title>")

// isCamera tells whether ip serves the camera's page.
func isCamera(ctx context.Context, client *http.Client, ip string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+ip+"/", nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	head, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return resp.StatusCode == http.StatusOK && bytes.Contains(head, camPage)
}

// localSubnets lists the 254 addresses of each private network the computer
// is on, as /24: a wider network is only scanned around the computer.
func localSubnets() [][]string {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	var nets [][]string
	seen := map[string]bool{}
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip := ipn.IP.To4()
		if ip == nil || !ip.IsPrivate() {
			continue
		}
		base := net.IPv4(ip[0], ip[1], ip[2], 0).String()
		if seen[base] {
			continue
		}
		seen[base] = true
		var hosts []string
		for i := 1; i < 255; i++ {
			if byte(i) != ip[3] {
				hosts = append(hosts, net.IPv4(ip[0], ip[1], ip[2], byte(i)).String())
			}
		}
		nets = append(nets, hosts)
	}
	return nets
}

// findCameras returns the addresses serving the camera's page, sorted.
func findCameras(ctx context.Context) []string {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	client := &http.Client{Timeout: 2 * time.Second}

	var mu sync.Mutex
	found := map[string]bool{}
	check := func(ip string) {
		if isCamera(ctx, client, ip) {
			mu.Lock()
			found[ip] = true
			mu.Unlock()
		}
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ips, _ := net.DefaultResolver.LookupHost(ctx, "openqiara.local")
		for _, ip := range ips {
			if net.ParseIP(ip).To4() != nil {
				check(ip)
			}
		}
	}()
	sem := make(chan struct{}, 64)
	for _, hosts := range localSubnets() {
		for _, ip := range hosts {
			wg.Add(1)
			sem <- struct{}{}
			go func() {
				defer func() { <-sem; wg.Done() }()
				check(ip)
			}()
		}
	}
	wg.Wait()

	var ips []string
	for ip := range found {
		ips = append(ips, ip)
	}
	slices.Sort(ips)
	return ips
}
