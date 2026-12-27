// Package freesms sends the alarm's alerts by SMS, through the notification
// service Free Mobile gives its subscribers: an HTTPS call sends one to the
// subscriber's own phone.
package freesms

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/caligone/openqiara/internal/camera"
	"github.com/caligone/openqiara/internal/config"
	"github.com/caligone/openqiara/internal/notify"
	"github.com/caligone/openqiara/internal/publisher"
)

const endpoint = "https://smsapi.free-mobile.fr/sendmsg"

const (
	queueSize = 16
	// maxRunes bounds a message: a label can be any length.
	maxRunes = 300
	// staleAfter is when a message that is not an alarm's is not worth
	// sending any more, alarmStaleAfter when an alarm's is not.
	staleAfter      = 10 * time.Minute
	alarmStaleAfter = 24 * time.Hour
)

// Why an SMS did not go.
var (
	ErrMissing  = errors.New("identifiant ou clé Free Mobile manquant")
	ErrRequest  = errors.New("demande incomplète, selon Free (HTTP 400)")
	ErrTooMany  = errors.New("trop de SMS envoyés en trop peu de temps")
	ErrRefused  = errors.New("refusé par Free : identifiant ou clé incorrect, ou option non activée dans l'Espace Abonné")
	ErrServer   = errors.New("erreur du serveur de Free")
	ErrNoAnswer = errors.New("serveur de Free injoignable")
)

// Hooks is what the messages need of the camera, called from the sender's
// own goroutine.
type Hooks struct {
	Sensors func() []camera.Sensor
	// TriggeredBy is the sensor that set the alarm off, 0 when not known.
	TriggeredBy func() int
}

// Sender sends the SMS. It implements publisher.Publisher.
type Sender struct {
	hooks  Hooks
	log    *slog.Logger
	client func() *http.Client
	url    string

	// Backoff between two tries.
	retryMin, retryMax time.Duration

	alarms chan note     // go first
	others chan note     // dropped for an alarm's
	alarm  chan struct{} // an alarm's message came in
	stop   context.CancelFunc

	mu      sync.Mutex
	cfg     config.SMSConfig
	err     string
	state   string
	sensors map[int]camera.Sensor // as last published
	seen    time.Time             // the last person told
}

var _ publisher.Publisher = (*Sender)(nil)

type note struct {
	at    time.Time
	alarm bool
	text  func() string
}

// New builds the sender. The camera has no CA certificates of its own:
// roots gives the bundle to check Free's with, only once one is needed.
func New(cfg config.SMSConfig, hooks Hooks, roots func() *x509.CertPool, logger *slog.Logger) *Sender {
	return &Sender{
		cfg: cfg, hooks: hooks, log: logger, url: endpoint,
		client: sync.OnceValue(func() *http.Client {
			return &http.Client{
				Timeout: 15 * time.Second,
				Transport: &http.Transport{
					Proxy: http.ProxyFromEnvironment, TLSClientConfig: &tls.Config{RootCAs: roots()}, IdleConnTimeout: time.Minute,
				},
				// The key must not follow a redirection.
				CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			}
		}),
		retryMin: 5 * time.Second, retryMax: time.Minute,
		alarms: make(chan note, queueSize), others: make(chan note, queueSize), alarm: make(chan struct{}, 1),
		sensors: map[int]camera.Sensor{},
	}
}

// SetConfig changes the settings, without a restart.
func (s *Sender) SetConfig(cfg config.SMSConfig) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg = cfg
}

func (s *Sender) config() config.SMSConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

// Send sends one SMS now, with the config as it is, enabled or not.
func (s *Sender) Send(ctx context.Context, text string) error {
	cfg := s.config()
	if cfg.User == "" || cfg.Pass == "" {
		return ErrMissing
	}
	if r := []rune(text); len(r) > maxRunes {
		text = string(r[:maxRunes-3]) + "..."
	}
	// In the URL, the only way that keeps the accents: Free loses them from a
	// JSON POST, and answers 400 to a form (both tried 2026-12-27).
	query := url.Values{"user": {cfg.User}, "pass": {cfg.Pass}, "msg": {text}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url+"?"+strings.ReplaceAll(query, "+", "%20"), nil)
	if err != nil {
		return ErrRequest // err tells the URL, and the key with it
	}
	resp, err := s.client().Do(req)
	if err != nil {
		var withURL *url.Error // the same
		if errors.As(err, &withURL) {
			err = withURL.Err
		}
		return fmt.Errorf("%w (%v)", ErrNoAnswer, err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusBadRequest:
		return ErrRequest
	case http.StatusPaymentRequired:
		return ErrTooMany
	case http.StatusForbidden:
		return ErrRefused
	}
	return fmt.Errorf("%w (HTTP %d)", ErrServer, resp.StatusCode)
}

// Test sends a test SMS and records how it went.
func (s *Sender) Test(ctx context.Context) error {
	err := s.Send(ctx, "OpenQiara : SMS de test. Les alertes de l'alarme arriveront ici.")
	s.setError(err)
	return err
}

// Error is why the last SMS did not go, "" when it did.
func (s *Sender) Error() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func (s *Sender) setError(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = ""
	if err != nil {
		s.err = err.Error()
	}
}

// Start sends the messages in the background, those queued before too.
func (s *Sender) Start(ctx context.Context, sensors []camera.Sensor, _ *publisher.CommandHandler) error {
	ctx, s.stop = context.WithCancel(ctx)
	s.mu.Lock()
	for _, sensor := range sensors {
		if _, ok := s.sensors[sensor.ID]; !ok {
			s.sensors[sensor.ID] = sensor
		}
	}
	s.mu.Unlock()
	if s.config().EventsMode() == "all" {
		s.enqueue(false, func() string { return "la caméra a démarré" })
	}
	go s.run(ctx)
	return nil
}

// Close stops sending.
func (s *Sender) Close() error {
	if s.stop != nil {
		s.stop()
	}
	return nil
}

// PublishAlarmState tells an intrusion, and with events "all" arming and
// disarming. It is called under the alarm engine's lock: it only queues.
func (s *Sender) PublishAlarmState(_ context.Context, state string) error {
	s.mu.Lock()
	prev := s.state
	s.state = state
	s.mu.Unlock()
	// The first state is the one restored at start, or retained by Alarmo's
	// broker: news only if the alarm is going off.
	if state == prev || prev == "" && state != "pending" && state != "triggered" {
		return nil
	}
	if !notify.AlarmUrgent(prev, state) && s.config().EventsMode() != "all" {
		return nil
	}
	switch {
	case state == "triggered":
		s.enqueue(true, func() string { return "ALARME DÉCLENCHÉE" + s.triggeredBy() })
	case state == "pending":
		s.enqueue(true, func() string { return "intrusion possible" + s.triggeredBy() })
	case state == "disarmed":
		s.enqueue(true, func() string { return "alarme désarmée" })
	case strings.HasPrefix(state, "armed_"):
		s.enqueue(true, func() string { return "alarme armée (" + notify.ModeName(state) + ")" })
	}
	return nil
}

// PublishSensorState tells a siren's low battery and a silent sensor.
func (s *Sender) PublishSensorState(_ context.Context, sensor camera.Sensor) error {
	s.mu.Lock()
	old, known := s.sensors[sensor.ID]
	s.sensors[sensor.ID] = sensor
	s.mu.Unlock()
	if !known {
		return nil
	}
	name := notify.SensorName(sensor)
	batteryLow, silent := notify.SensorUrgent(old, sensor)
	if batteryLow {
		s.enqueue(false, func() string { return fmt.Sprintf("%s, batterie faible (%d %%)", name, sensor.Battery) })
	}
	if silent {
		s.enqueue(false, func() string { return name + " ne répond plus" })
	}
	return nil
}

// PersonSeen tells that the camera sees someone while nobody should be
// there.
func (s *Sender) PersonSeen() {
	s.mu.Lock()
	news := notify.Away(s.state) && time.Since(s.seen) >= notify.PersonQuiet
	if news {
		s.seen = time.Now()
	}
	s.mu.Unlock()
	if news {
		s.enqueue(true, func() string { return "personne détectée par la caméra" })
	}
}

func (s *Sender) triggeredBy() string {
	if name := notify.NameOf(s.hooks.Sensors(), s.hooks.TriggeredBy()); name != "" {
		return " par " + name
	}
	return ""
}

// enqueue never blocks: the alarm must not wait for a phone network.
func (s *Sender) enqueue(alarm bool, text func() string) {
	if !s.config().Enabled {
		return
	}
	queue := s.others
	if alarm {
		queue = s.alarms
	}
	select {
	case queue <- note{at: time.Now(), alarm: alarm, text: text}:
	default:
		s.log.Warn("sms: too many messages waiting, one dropped")
		return
	}
	if alarm {
		select {
		case s.alarm <- struct{}{}:
		default:
		}
	}
}

func (s *Sender) run(ctx context.Context) {
	for {
		select {
		case n := <-s.alarms:
			s.deliver(ctx, n)
			continue
		default:
		}
		select {
		case n := <-s.alarms:
			s.deliver(ctx, n)
		case n := <-s.others:
			s.deliver(ctx, n)
		case <-ctx.Done():
			return
		}
	}
}

// deliver sends a message, again and again while it may still go through
// and matters. Free limits the SMS sent in a row: another try waits, but one
// that is not an alarm's gives way to an alarm's.
func (s *Sender) deliver(ctx context.Context, n note) {
	// The time it happened: an SMS can come late.
	text := "OpenQiara : " + n.text() + " à " + n.at.Format("15:04") + "."
	limit := staleAfter
	if n.alarm {
		limit = alarmStaleAfter
	}
	for wait := s.retryMin; ; wait = min(2*wait, s.retryMax) {
		if !s.config().Enabled { // turned off meanwhile
			return
		}
		select { // of the alarm's messages sent already
		case <-s.alarm:
		default:
		}
		if !n.alarm && len(s.alarms) > 0 {
			s.log.Warn("sms: message dropped for an alarm's")
			return
		}
		err := s.Send(ctx, text)
		if ctx.Err() != nil {
			return
		}
		s.setError(err)
		if err == nil {
			s.log.Info("sms: sent", "alarm", n.alarm)
			return
		}
		if errors.Is(err, ErrMissing) || errors.Is(err, ErrRequest) || errors.Is(err, ErrRefused) {
			s.log.Error("sms: refused", "error", err)
			return
		}
		if time.Since(n.at) > limit {
			s.log.Warn("sms: message too old, dropped", "error", err)
			return
		}
		s.log.Warn("sms: not sent", "error", err, "retry_in", wait)
		wake := s.alarm
		if n.alarm {
			wake = nil
		}
		select {
		case <-time.After(wait):
		case <-wake:
		case <-ctx.Done():
			return
		}
	}
}
