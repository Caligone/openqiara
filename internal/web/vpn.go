package web

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"rsc.io/qr"

	"github.com/caligone/openqiara/internal/vpn"
)

// VPN is a vpn.Manager.
type VPN interface {
	Status() vpn.Status
	Enable(ctx context.Context, on bool) error
	Check(ctx context.Context)
	PortOpened(ctx context.Context) error
	SetHost(host string) error
	AddPhone(name string) (id int, conf string, err error)
	RenewPhone(id int) (conf string, err error)
	RemovePhone(id int) error
}

// SetVPN gives the page the way in from outside. Call before Start.
func (s *Server) SetVPN(v VPN) { s.vpn = v }

func (s *Server) vpnRoutes(mux *http.ServeMux) {
	if s.vpn == nil {
		return
	}
	mux.HandleFunc("GET /api/v1/vpn", s.limitBody(s.handleGetVPN))
	mux.HandleFunc("PUT /api/v1/vpn", s.limitBody(s.handlePutVPN))
	mux.HandleFunc("POST /api/v1/vpn/phones", s.limitBody(s.handleAddPhone))
	mux.HandleFunc("PUT /api/v1/vpn/phones/{id}", s.limitBody(s.handleRenewPhone))
	mux.HandleFunc("DELETE /api/v1/vpn/phones/{id}", s.limitBody(s.handleRemovePhone))
	mux.HandleFunc("POST /api/v1/commands/vpn/check", s.limitBody(s.handleCheckVPN))
}

// vpnContext outlives the request, for a page closed too early not to leave
// the router half asked. The manager sets its own limits.
func vpnContext(r *http.Request) context.Context { return context.WithoutCancel(r.Context()) }

func (s *Server) handleGetVPN(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.vpn.Status())
}

func (s *Server) handleCheckVPN(w http.ResponseWriter, r *http.Request) {
	s.vpn.Check(vpnContext(r))
	writeJSON(w, http.StatusOK, s.vpn.Status())
}

func (s *Server) handlePutVPN(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled    *bool   `json:"enabled"`
		Host       *string `json:"host"`
		PortOpened bool    `json:"port_opened"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "JSON invalide")
		return
	}
	if req.Enabled == nil && req.Host == nil && !req.PortOpened {
		writeErr(w, http.StatusBadRequest, "enabled, host ou port_opened requis")
		return
	}
	// Without a password, whoever is on the Wi-Fi once could let their own
	// phone in for good.
	if req.Enabled != nil && *req.Enabled && !s.store.Get().Admin.AuthEnabled() {
		writeErr(w, http.StatusConflict, "choisissez d'abord un mot de passe admin (Réglages > Sécurité)")
		return
	}
	ctx := vpnContext(r)
	if req.Host != nil {
		if err := s.vpn.SetHost(*req.Host); err != nil {
			writeVPNErr(w, err)
			return
		}
	}
	if req.Enabled != nil {
		if err := s.vpn.Enable(ctx, *req.Enabled); err != nil {
			writeVPNErr(w, err)
			return
		}
	}
	if req.PortOpened {
		if err := s.vpn.PortOpened(ctx); err != nil {
			s.log.Warn("vpn: the home's address was not found", "error", err)
			writeErr(w, http.StatusBadGateway, "adresse Internet de la maison introuvable : indiquez-la, ou un nom de domaine")
			return
		}
	}
	writeJSON(w, http.StatusOK, s.vpn.Status())
}

func (s *Server) handleAddPhone(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "JSON invalide")
		return
	}
	id, conf, err := s.vpn.AddPhone(req.Name)
	s.writePhone(w, id, conf, err)
}

func (s *Server) handleRenewPhone(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "téléphone invalide")
		return
	}
	conf, err := s.vpn.RenewPhone(id)
	s.writePhone(w, id, conf, err)
}

func (s *Server) handleRemovePhone(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "téléphone invalide")
		return
	}
	if err := s.vpn.RemovePhone(id); err != nil {
		writeVPNErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.vpn.Status())
}

// writePhone answers what a phone has to load, once: it holds its private key.
func (s *Server) writePhone(w http.ResponseWriter, id int, conf string, err error) {
	if err != nil {
		writeVPNErr(w, err)
		return
	}
	img, err := qrImage(conf)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "QR code impossible")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "config": conf, "qr": img})
}

func writeVPNErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, vpn.ErrName):
		writeErr(w, http.StatusBadRequest, "donnez un nom au téléphone, 40 caractères au plus")
	case errors.Is(err, vpn.ErrHost):
		writeErr(w, http.StatusBadRequest, "ni un nom de domaine, ni une adresse IPv4")
	case errors.Is(err, vpn.ErrNoPhone):
		writeErr(w, http.StatusNotFound, "téléphone inconnu")
	case errors.Is(err, vpn.ErrTooMany):
		writeErr(w, http.StatusConflict, "trop de téléphones : retirez-en un")
	case errors.Is(err, vpn.ErrNotReady):
		writeErr(w, http.StatusConflict, "l'accès de dehors n'est pas encore prêt")
	default:
		writeErr(w, http.StatusInternalServerError, "échec : "+err.Error())
	}
}

// qrImage draws text as a QR code, for an <img>.
func qrImage(text string) (string, error) {
	c, err := qr.Encode(text, qr.L)
	if err != nil {
		return "", err
	}
	const margin = 4 // asked by the standard
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %[1]d" shape-rendering="crispEdges"><path fill="#fff" d="M0 0h%[1]dv%[1]dH0z"/><path d="`, c.Size+2*margin)
	for y := range c.Size {
		for x := range c.Size {
			if c.Black(x, y) {
				fmt.Fprintf(&b, "M%d %dh1v1h-1z", x+margin, y+margin)
			}
		}
	}
	b.WriteString(`"/></svg>`)
	return "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte(b.String())), nil
}
