package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/caligone/openqiara/internal/alarm"
	"github.com/caligone/openqiara/internal/camera"
	"github.com/caligone/openqiara/internal/charmux"
	"github.com/caligone/openqiara/internal/config"
	"github.com/caligone/openqiara/internal/hlevents"
	"github.com/caligone/openqiara/internal/hlsserver"
	"github.com/caligone/openqiara/internal/mdns"
	"github.com/caligone/openqiara/internal/mediahub"
	"github.com/caligone/openqiara/internal/mqtt"
	"github.com/caligone/openqiara/internal/ntfy"
	"github.com/caligone/openqiara/internal/ota"
	"github.com/caligone/openqiara/internal/publisher"
	"github.com/caligone/openqiara/internal/rtspserver"
	"github.com/caligone/openqiara/internal/web"
	staticweb "github.com/caligone/openqiara/web"
)

// Build-time variables injected via -ldflags. Stay as "dev" / "" when
// building locally without the release workflow.
//
//	go build -ldflags="-X main.version=v0.1.0-alpha.1 -X main.commit=abc1234 -X main.date=2026-05-15"
var (
	version = "dev"
	commit  = ""
	date    = ""
)

// BuildInfo returns the version string shown in /api/status and the
// -version output. Always non-empty.
func BuildInfo() string {
	s := version
	if commit != "" {
		s += " (" + commit
		if date != "" {
			s += ", " + date
		}
		s += ")"
	}
	return s
}

func main() {
	configPath := flag.String("config", "/data/openqiara.json", "path to config file")
	webAddr := flag.String("web", ":80", "web UI listen address")
	debugAPI := flag.Bool("debug", false, "enable /api/v1/commands/debug/* endpoints (PKT raw, siren raw — can brick the MCU)")
	showVersion := flag.Bool("version", false, "print version and exit")
	// logPath="" → stdout (dev). Sinon, lumberjack écrit dans le fichier
	// avec rotation (cap dur, indispensable sur /data ~20 MB).
	logPath := flag.String("log", "", "path to log file with rotation; empty = stdout")
	logMaxMB := flag.Int("log-max-mb", 1, "max size per log file (MB) before rotation")
	logMaxBackups := flag.Int("log-max-backups", 3, "max number of rotated files to keep")
	logLevel := flag.String("log-level", "info", "debug, info, warn or error; debug traces every radio frame")
	flag.Parse()

	if *showVersion {
		fmt.Println(BuildInfo())
		os.Exit(0)
	}

	logWriter := newLogWriter(*logPath, *logMaxMB, *logMaxBackups)
	var level slog.Level
	if err := level.UnmarshalText([]byte(*logLevel)); err != nil {
		fmt.Fprintln(os.Stderr, "openqiarad:", err)
		os.Exit(2)
	}
	logger := slog.New(slog.NewTextHandler(logWriter, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(logger)
	logger.Info("openqiarad starting", "version", BuildInfo(), "config", *configPath)

	store := config.NewStore(*configPath)
	if err := store.Load(); err != nil {
		logger.Error("failed to load config", "error", err)
		os.Exit(1)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go mdns.KeepJoined(ctx, "ssv0", logger)

	if isSatellite() {
		runSatellite(ctx, store, *webAddr, logger)
		return
	}
	// Not on a satellite: its code is its hub's.
	replacePublicPin(store, logger)
	cfg := store.Get()

	// openqiarad is the radio gateway: it takes the radio over from the MCU.
	cam := createCamera(ctx, store, *webAddr, logger)
	if cam == nil {
		logger.Error("no camera backend available")
		os.Exit(1)
	}
	defer func() { _ = cam.Close() }()

	sensors := cam.CachedSensors()
	logger.Info("sensors loaded", "count", len(sensors))
	for _, s := range sensors {
		logger.Info("sensor", "id", s.ID, "type", s.Type, "reachable", s.Reachable)
	}

	// Publishers (MQTT and/or HomeKit)
	var pubs []publisher.Publisher

	// alarmState est lu/écrit par 5 goroutines (handlers MQTT, alarm engine,
	// SSE callback, alarmo subscribe). atomic.Pointer évite la data race
	// constatée par -race avant 2026-05-15. Helpers définis pour ne pas
	// répéter le boilerplate Load()/Store() partout.
	var alarmStateBox atomic.Pointer[string]
	setAlarmState := func(s string) { alarmStateBox.Store(&s) }
	getAlarmState := func() string {
		if p := alarmStateBox.Load(); p != nil {
			return *p
		}
		return ""
	}
	// Empty until the alarm engine (standalone) or Alarmo sets it: a
	// "disarmed" default here was republished by OnConnect before the real
	// state loaded, a phantom disarm in HA at every boot (#58).

	// The alarm mode is the one the camera started with: changed from the web
	// page, it waits for a reboot. The engine, the subscription to Alarmo and
	// the HA and HomeKit panels are all set up for one mode; following the
	// setting live left an armed house unwatched until the reboot.
	standalone := cfg.AlarmMode() == "standalone"

	// Command handler shared by all publishers
	cmds := &publisher.CommandHandler{
		OnAlarmCommand: func(state string) {
			logger.Info("alarm command", "state", state)
			setAlarmState(state)
			webSrvSetAlarm(state, pubs, ctx, logger)
		},
		OnShutterCommand: func(open bool) {
			logger.Info("shutter command from HomeKit", "open", open)
			if err := cam.SetShutter(ctx, open); err != nil {
				logger.Error("shutter command failed", "error", err)
			}
		},
		OnSirenCommand: func(sensorID int, on bool) {
			// Délégué à l'interface cam.Client.
			if on {
				logger.Info("siren command: wail", "sensor_id", sensorID)
				if err := cam.TriggerSirenAlarm(ctx, sensorID, store.Get().WailDuration()); err != nil {
					logger.Error("siren command failed", "error", err)
				}
			} else {
				logger.Info("siren command: stop", "sensor_id", sensorID)
				if err := cam.StopSiren(ctx, sensorID); err != nil {
					logger.Error("siren stop failed", "error", err)
				}
			}
		},
	}

	// MQTT publisher
	var mqttPub *publisher.MQTTPublisher
	mqttConnected := func() bool { return mqttPub != nil && mqttPub.IsConnected() }
	if cfg.MQTT.Broker != "" {
		mqttCfg := mqtt.Config{
			Broker:        cfg.MQTT.Broker,
			Username:      cfg.MQTT.Username,
			Password:      cfg.MQTT.Password,
			TopicPrefix:   cfg.MQTT.TopicPrefix,
			TLSCACert:     cfg.MQTT.TLSCACert,
			TLSClientCert: cfg.MQTT.TLSClientCert,
			TLSClientKey:  cfg.MQTT.TLSClientKey,
			TLSInsecure:   cfg.MQTT.TLSInsecure,
		}
		cameraID := cfg.CameraID
		if cameraID != "" && !config.ValidCameraID(cameraID) {
			logger.Error("camera_id ignored: lowercase letters and digits, words joined by _, 32 at most", "camera_id", cameraID)
			cameraID = ""
		}
		mqttCfg.TopicPrefix = mqtt.TopicPrefix(mqttCfg.TopicPrefix, cameraID)
		mqtt.SetCameraVersion(BuildInfo())
		mqtt.SetCameraID(cameraID)
		mqttPub = publisher.NewMQTTPublisher(mqttCfg, logger)
		// In alarmo mode, don't publish our own alarm_control_panel entity —
		// Alarmo is the source of truth for the alarm state in HA.
		mqttPub.PublishAlarmEntity = standalone

		// Re-pushed on every (re)connect so HA recovers after a broker/HA
		// restart without a daemon reboot.
		mqttPub.HAPublisher().SetOnConnect(func() {
			republishSensorStates(ctx, cam.CachedSensors(), mqttPub.PublishSensorState, logger)
			if err := mqttPub.HAPublisher().PublishShutterState(ctx, !store.Get().ShutterClosed); err != nil {
				logger.Warn("republish shutter state on connect failed", "error", err)
			}
			// Republish the current alarm state too, so HA recovers the real
			// state after a broker/HA restart that dropped the retained value.
			// Standalone only — in alarmo mode HA Alarmo owns the panel and we
			// don't publish a standalone alarm entity. See #29.
			if standalone {
				if st := getAlarmState(); st != "" {
					if err := mqttPub.PublishAlarmState(ctx, st); err != nil {
						logger.Warn("republish alarm state on connect failed", "error", err)
					}
				}
			}
		})

		// Start no longer fails on an unreachable broker: paho reconnects in the
		// background and re-publishes discovery + state via OnConnect.
		if err := mqttPub.Start(ctx, sensors, cmds); err != nil {
			logger.Error("failed to start MQTT publisher", "error", err)
		} else {
			pubs = append(pubs, mqttPub)
			logger.Info("MQTT publisher started", "broker", cfg.MQTT.Broker)

			// Setup shutter command handler
			mqttPub.HAPublisher().SetupShutterCommandHandler(func(open bool) {
				if err := cam.SetShutter(ctx, open); err != nil {
					logger.Warn("shutter command failed", "error", err)
				}
			}, logger)
			mqttPub.HAPublisher().SetupSatelliteShutterHandler(func(id int, open bool) {
				if err := cam.SetSatelliteShutter(ctx, id, open); err != nil {
					logger.Warn("satellite shutter command failed", "id", id, "error", err)
				}
			})
		}
	} else {
		logger.Warn("no MQTT broker configured")
	}

	// Shared media pipeline: hlcamd's 1080p stream and microphone, read
	// once from the loopback multicast and fanned out to HomeKit (SRTP),
	// RTSP and the HLS of /stream/. hlcamd freezes silently after a few
	// hours (feedback_hlcamd_freeze_after_hours.md): the resumer wakes it
	// when the hub's samples stop.
	var mediaHub *mediahub.Hub
	hlcamdResumer := camera.NewHlcamdResumer(func() time.Time { return mediaHub.LastSample() }, 10*time.Second, 5*time.Second, logger)
	hlcamdResumer.OnDead = rebootForVideo(logger)
	mediaHub = mediahub.New("multicast 1080p + audio", mediahub.Multicast(camera.MulticastVideoMain, camera.MulticastAudio, logger), hlcamdResumer, logger)
	hlsSrv := hlsserver.New(mediaHub, true, logger)

	go func() {
		select {
		case <-time.After(10 * time.Second): // hlcamd registers on fbxbus
			hlcamdResumer.Shutter(ctx, !store.Get().ShutterClosed)
		case <-ctx.Done():
		}
	}()

	// HomeKit publisher
	var hkPub *publisher.HomeKitPublisher
	if cfg.HomeKit.Enabled {
		hkPub = publisher.NewHomeKitPublisher(publisher.HomeKitConfig{
			Pin:  cfg.HomeKit.Pin,
			Name: cfg.HomeKit.Name,
			// Don't expose our SecuritySystem when Alarmo already exposes one
			// via HA's HomeKit integration — avoids showing 2 alarm panels.
			ExposeAlarm: standalone,
			Camera: publisher.CameraConfig{
				Enabled: cfg.HomeKit.Camera.Enabled,
				Name:    cfg.HomeKit.Camera.Name,
			},
		}, logger)
		hkPub.PublishShutterState(!store.Get().ShutterClosed)
		if err := hkPub.Start(ctx, sensors, cmds); err != nil {
			logger.Error("failed to start HomeKit publisher", "error", err)
		} else {
			pubs = append(pubs, hkPub)
			logger.Info("HomeKit publisher started")
		}
	}

	// Phone alerts. Always there, even off: the settings are read at each
	// event, a change needs no restart.
	phones := ntfy.NewSender(func() ntfy.Server { return ntfyServer(store.Get().Ntfy) },
		func() string { return ntfyCamera(ownMAC()) }, logger)
	go phones.Run(ctx)
	ntfyPub := publisher.NewNtfyPublisher(store.Get, phones.Send)
	_ = ntfyPub.Start(ctx, sensors, nil)
	pubs = append(pubs, ntfyPub)
	if firstStart(bootMarker) && store.Get().Ntfy.EventsMode() != "none" {
		phones.Send(ntfy.Message{Title: "Caméra démarrée", Text: "Les alertes sont actives.", Tag: "movie_camera", Priority: ntfy.Quiet})
	}

	// The video pipeline follows the privacy shutter (#50): paused while
	// closed, at start too. hlcamd starts paused; this replaces the
	// resume_streams boot.sh sent. HA and HomeKit follow it too, whoever
	// moved it.
	if rc, ok := cam.(*camera.RadioClient); ok {
		rc.OnShutter = func(ctx context.Context, open bool) {
			if err := store.Update(func(c *config.Config) { c.ShutterClosed = !open }); err != nil {
				logger.Warn("shutter state not saved", "error", err)
			}
			hlcamdResumer.Shutter(ctx, open)
			if mqttPub != nil {
				if err := mqttPub.HAPublisher().PublishShutterState(ctx, open); err != nil {
					logger.Warn("publish shutter state failed", "error", err)
				}
			}
			if hkPub != nil {
				hkPub.PublishShutterState(open)
			}
		}
	}

	// RTSP server — standard H.264 + AAC-LC stream for Scrypted/Frigate/VLC.
	if cfg.RTSP.Enabled {
		listen := cfg.RTSP.Listen
		if listen == "" {
			listen = ":8554"
		}
		rtspSrv := rtspserver.New(rtspserver.Config{
			AnyAddress: cfg.RemoteVideo,
			Listen:     listen,
			Path:       cfg.RTSP.Path,
			Audio:      true,
			// Next to the alarm state, on /data, so DESCRIBE has the
			// parameter sets right after a reboot.
			ParamsFile: "/data/openqiara_rtsp_h264_params",
		}, mediaHub, logger)
		if err := rtspSrv.Start(ctx); err != nil {
			logger.Error("failed to start RTSP server", "error", err)
		} else {
			logger.Info("RTSP server started", "listen", listen)
		}
	}

	// Web UI
	mqttCB := &web.MQTTCallbacks{
		OnSensorRenamed: func(ctx context.Context, sensor camera.Sensor) error {
			if mqttPub == nil {
				return nil
			}
			hp := mqttPub.HAPublisher()
			if err := hp.PublishDiscovery(ctx, sensor); err != nil {
				return err
			}
			for _, extra := range mqtt.BuildExtraDiscoveryTopics(hp.Prefix(), sensor) {
				_ = hp.PublishRaw(ctx, extra.Topic, extra.Payload)
			}
			return nil
		},
		OnSensorDeleted: func(ctx context.Context, sensorID int) error {
			if mqttPub == nil {
				return nil
			}
			return mqttPub.HAPublisher().RemoveDiscovery(ctx, sensorID)
		},
		OnSensorsChanged: func(ctx context.Context) {
			// Rebuild HomeKit bridge so newly paired sensors appear and
			// removed sensors disappear. AIDs are derived from sensor.ID
			// so existing accessories survive the rebuild.
			if hkPub == nil {
				return
			}
			if err := hkPub.RebuildBridge(cam.CachedSensors()); err != nil {
				logger.Warn("homekit rebuild failed", "error", err)
			}
		},
		OnAlarmStateChanged: func(ctx context.Context, state string) error {
			setAlarmState(state)
			for _, p := range pubs {
				if err := p.PublishAlarmState(ctx, state); err != nil {
					logger.Warn("publish alarm state failed", "error", err)
				}
			}
			return nil
		},
	}
	var webSrv *web.Server
	if cfg.WebEnabled() {
		webSrv = web.NewServer(cam, store, mqttConnected, mqttCB, staticweb.StaticFiles, logger)
		webSrv.SetVersion(BuildInfo())
		webSrv.SetPhones(phones)
		if *debugAPI {
			webSrv.EnableDebugEndpoints()
			logger.Warn("debug API endpoints enabled — DO NOT use in production")
		}
		if err := webSrv.Start(*webAddr); err != nil {
			logger.Error("failed to start web server", "error", err)
			os.Exit(1)
		}
		defer func() {
			// Shutdown avec timeout : sans ça, les connexions SSE ouvertes
			// (clients UI temps réel) bloquent indéfiniment et killall finit
			// par avoir 2 instances qui se battent pour le port HK.
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = webSrv.Shutdown(shutdownCtx)
		}()

		// mDNS announce: openqiara.local on the web port.
		if port := parseListenPort(*webAddr); port > 0 {
			go func() {
				if err := mdns.Announce(ctx, port, logger); err != nil && ctx.Err() == nil {
					logger.Warn("mdns announce failed", "error", err)
				}
			}()
		}
	} else {
		logger.Info("web server disabled in config (headless mode)")
	}

	// hl_event_collectd → MQTT dispatcher (IntelliVision detections).
	//
	// hlcamd remet ses détections IV (human/pet) à hl_event_collectd sur
	// fbxbus, nom qu'openqiarad tient (event_collector.go) : on les
	// transforme en états binary_sensor MQTT pour Home Assistant.
	//
	// Le dispatcher maintient un état par object_id avec auto-expire après
	// 30s sans Exit/Lost (au cas où la cam perd l'objet en cours). Le sink
	// reçoit chaque transition et publie sur MQTT.
	if mqttPub != nil {
		// Publish discovery une fois (HA va auto-créer les entités).
		if err := mqttPub.HAPublisher().PublishIVDiscovery(ctx); err != nil {
			logger.Warn("mqtt: publish IV discovery failed", "error", err)
		}
		// État initial false sur les deux topics — sans ça HA garde
		// "unknown" tant qu'aucune détection de cette classe n'est jamais
		// arrivée, ce qui est moche dans le dashboard.
		for _, kind := range []string{"human", "pet"} {
			if err := mqttPub.HAPublisher().PublishIVDetection(ctx, kind, false, 0, ""); err != nil {
				logger.Warn("mqtt: publish IV initial state failed", "kind", kind, "error", err)
			}
		}
	}
	sight := &inSight{set: func(human, pet bool) {
		if rc, ok := cam.(*camera.RadioClient); ok {
			rc.SetInSight(human, pet) // the camera as a sensor of the alarm (#120)
		}
		if hkPub != nil && hkPub.Camera() != nil {
			hkPub.Camera().SetMotion(human || pet) // HomeKit Secure Video's trigger
		}
	}}
	ivDispatcher := hlevents.NewDispatcher(logger, func(det hlevents.Detection) {
		sight.handle(det)
		kind := "human"
		if det.Class == hlevents.IVClassPet {
			kind = "pet"
		} else if det.Class != hlevents.IVClassHuman {
			// Classe inconnue (jamais observée en live) : skip.
			return
		}
		if mqttPub != nil {
			if err := mqttPub.HAPublisher().PublishIVDetection(ctx, kind, det.Present, det.Confidence, det.ObjectID); err != nil {
				logger.Warn("mqtt: publish IV detection failed",
					"kind", kind, "present", det.Present, "error", err)
			}
		}
	}, 30*time.Second)
	go serveEventCollector(ctx, ivDispatcher, logger)
	if rc, ok := cam.(*camera.RadioClient); ok {
		go watchReadings(ctx, rc.SetReadings, logger)
	}

	// hlcamdResumer + mediaHub sont créés plus haut (avant HomeKit/RTSP).
	// On les branche ici sur les consommateurs dont le handle n'existe
	// qu'après Start (web UI, caméra HK).
	if webSrv != nil {
		webSrv.SetHlcamdResumer(hlcamdResumer)
		webSrv.SetHLS(hlsSrv)
	}
	if hkPub != nil && hkPub.Camera() != nil {
		hkPub.Camera().SetMediaHub(mediaHub)
	}

	// OTA updater — interroge GitHub Releases pour proposer des
	// updates depuis l'UI. Un état d'alarme inconnu (Alarmo sans MQTT)
	// compte comme pas désarmée.
	disarmed := func() bool { return getAlarmState() == string(alarm.StateDisarmed) }
	otaClient, otaInstaller := newUpdater(func() bool { return !disarmed() }, logger)
	if webSrv != nil {
		webSrv.SetOTA(otaClient, otaInstaller)
		// Satellite cameras run this one's release (#96).
		webSrv.SetSatelliteUpdate(func() (string, bool) { return ota.AdoptedTag(BuildInfo()), disarmed() })
	}
	go ota.RunAuto(ctx, otaClient, otaInstaller, ota.AutoConfig{
		Enabled:  func() bool { return store.Get().Update.Auto },
		Disarmed: disarmed,
		Every:    6 * time.Hour,
		First:    10 * time.Minute,
	}, logger)

	// Alarm engine — standalone state machine for arm/disarm/triggered logic.
	// Config provider reads night_mode from the config store on each query.
	// alarmConfigFor mappe la config sensor vers le format attendu par
	// l'engine : NightAllowed = capteur ignoré en mode nuit, Instant = pas
	// de délai d'entrée.
	alarmConfigFor := func(sensorID int) alarm.SensorConfig {
		for _, se := range store.Get().Sensors {
			if se.ID == sensorID {
				return alarm.SensorConfig{NightAllowed: se.NightAllowed, Instant: se.Instant}
			}
		}
		return alarm.SensorConfig{}
	}
	// The siren keeps the alarm (internal/alarm): the standalone engine
	// drives it, and in alarmo mode sirenCtrl mirrors Alarmo's state on it.
	siren := alarm.NewSirenDriver(nativeSiren{ctx: ctx, cam: cam, store: store}, logger)
	sirenCtrl := newSirenController(ctx, siren)
	// The privacy shutter follows the alarm if asked to
	// (alarm.shutter_follows: away only, or every armed mode), in both
	// modes; closed while disarmed. The option is read at each change, no
	// restart needed.
	shutterCtrl := newShutterController(ctx, allShutters(cam), func() string { return store.Get().ShutterFollowsMode() }, logger)
	shutterCtrl.atStart = func(state string) (bool, bool) { return store.Get().ShutterAtStart(state) }
	shutterCtrl.setAtStart = cam.SetShutter

	alarmStateCallback := func(snap alarm.Snapshot) {
		logger.Info("alarm state", "state", snap.State, "prev", snap.PreviousState, "trigger", snap.TriggeredBy, "remaining", snap.TimerRemaining)
		setAlarmState(string(snap.State))
		// During the exit delay, the engine's mode is the one being armed.
		shutterCtrl.Handle(string(snap.State), string(snap.PreviousState))
		if webSrv == nil {
			for _, p := range pubs {
				_ = p.PublishAlarmState(ctx, string(snap.State))
			}
			return
		}
		webSrv.SetAlarmState(string(snap.State))
		// Push to SSE clients immediately (don't wait for the next tick).
		webSrv.PublishEvent("alarm", web.AlarmSnapshot{
			State:          string(snap.State),
			ArmedAt:        snap.ArmedAt,
			TriggeredBy:    snap.TriggeredBy,
			PreviousState:  string(snap.PreviousState),
			TimerRemaining: snap.TimerRemaining,
		})
		for _, p := range pubs {
			_ = p.PublishAlarmState(ctx, string(snap.State))
		}
	}
	// Only spin up the local alarm engine in standalone mode. In alarmo
	// mode HA Alarmo is the source of truth and the engine would just
	// shadow its state, causing drift and useless persistence churn.
	var alarmEngine *alarm.Engine
	if standalone {
		alarmEngine = alarm.New(alarmStateFile, siren, alarmConfigFor, alarmStateCallback, logger)
		cfg := store.Get()
		alarmEngine.SetTimings(cfg.ArmingDelay(), cfg.PendingDelay())
		if err := alarmEngine.Load(); err != nil {
			logger.Warn("alarm: load failed, starting fresh", "error", err)
		}
		if webSrv != nil {
			webSrv.SetAlarmProvider(&alarmAdapter{eng: alarmEngine})
			webSrv.SetAlarmState(string(alarmEngine.Snapshot().State))
		}
		initSnap := alarmEngine.Snapshot()
		setAlarmState(string(initSnap.State))
		shutterCtrl.Handle(string(initSnap.State), string(initSnap.PreviousState)) // the restored state: alarm.shutter_at_start
		// Push the restored state to every publisher. Load() restores the
		// state without firing onChange, and MQTT's Start() publishes a
		// hard "disarmed" retained at discovery — so without this, HA/HomeKit
		// keep showing disarmed after a reboot even though the alarm is armed
		// (or triggered). This overwrites that stale retained value. See #29.
		for _, p := range pubs {
			if err := p.PublishAlarmState(ctx, string(initSnap.State)); err != nil {
				logger.Warn("publish restored alarm state failed", "error", err)
			}
		}
		logger.Info("alarm engine started", "state", initSnap.State)
	} else {
		// Left armed by the standalone mode, it would arm the house when that
		// mode is chosen again, weeks later.
		if err := os.Remove(alarmStateFile); err != nil && !os.IsNotExist(err) {
			logger.Warn("alarm: old standalone state not removed", "error", err)
		}
		logger.Info("alarm engine skipped (alarmo mode — HA Alarmo is the source of truth)")
	}

	// dispatchAlarmCommand routes a user alarm command (from web, HomeKit, MQTT or KPD)
	// according to the mode in service:
	//   - mode "standalone": feed the local alarm.Engine
	//   - mode "alarmo":     forward to alarmo/command MQTT topic (no local engine)
	// `source` qualifie l'origine : SourceLocal (KPD physique = délai armement
	// appliqué) vs SourceRemote (HK/web/MQTT = armement immédiat, sinon un intrus
	// aurait 60s pour fuir après alerte distante).
	dispatchAlarmCommand := func(cmd string, source alarm.Source) error {
		// Normalise "ARM_AWAY"/"armed_away" → "arm_away" etc.
		switch cmd {
		case "disarmed", "DISARM":
			cmd = "disarm"
		case "armed_away", "ARM_AWAY":
			cmd = "arm_away"
		case "armed_night", "ARM_NIGHT":
			cmd = "arm_night"
		}
		if cmd != "disarm" && cmd != "arm_away" && cmd != "arm_night" {
			return nil
		}

		if !standalone {
			topic, _ := store.Get().AlarmoTopics()
			var payload string
			switch cmd {
			case "arm_away":
				payload = "ARM_AWAY"
			case "arm_night":
				payload = "ARM_NIGHT"
			case "disarm":
				payload = "DISARM"
			}
			err := errors.New("no MQTT broker configured")
			if mqttPub != nil {
				// PublishCommand, not PublishRaw: a retained ARM_AWAY is
				// replayed to Alarmo every time it reconnects, so it would
				// re-arm from a stale command after each HA restart.
				err = mqttPub.HAPublisher().PublishCommand(ctx, topic, []byte(payload))
			}
			if err != nil {
				logger.Warn("alarmo command publish failed", "topic", topic, "payload", payload, "error", err)
				return err
			}
			logger.Info("alarm command → alarmo", "topic", topic, "payload", payload, "source", source)
			return nil
		}
		// standalone: feed the local engine.
		logger.Info("alarm command → engine", "cmd", cmd, "source", source)
		alarmEngine.HandleCommand(cmd, source)
		return nil
	}

	// Wire up alarm commands from publishers (MQTT/HomeKit) to the dispatcher.
	// MQTT et HomeKit = sources distantes (skip délai d'armement).
	cmds.OnAlarmCommand = func(cmd string) { _ = dispatchAlarmCommand(cmd, alarm.SourceRemote) }
	mqttCB.OnAlarmCommand = func(_ context.Context, cmd string) error {
		return dispatchAlarmCommand(cmd, alarm.SourceRemote)
	}

	// Subscribe to alarmo/state to reflect Alarmo's state in our UI when in
	// alarmo mode.
	if mqttPub != nil && !standalone {
		_, alarmoStateTopic := store.Get().AlarmoTopics()
		mqttPub.HAPublisher().Subscribe(alarmoStateTopic, func(topic string, payload []byte) {
			state := string(payload)
			prev := getAlarmState()
			logger.Info("alarmo state received", "state", state, "prev", prev)
			if webSrv != nil {
				webSrv.SetAlarmState(state)
				webSrv.PublishEvent("alarm", web.AlarmSnapshot{State: state})
			}
			for _, p := range pubs {
				_ = p.PublishAlarmState(ctx, state)
			}
			sirenCtrl.Handle(state)
			shutterCtrl.Handle(state, "") // Alarmo does not tell the mode it arms
			setAlarmState(state)
		})
	}

	// Ensure publishers are closed on exit
	defer func() {
		for _, p := range pubs {
			_ = p.Close()
		}
	}()

	// The siren's reports: the driver brings the siren back to the state
	// wanted, and in standalone mode they move the alarm on.
	onSirenState := func(state string) {
		siren.HandleReport(alarm.SirenState(state))
		if alarmEngine != nil {
			alarmEngine.HandleSirenState(alarm.SirenState(state))
		}
	}

	// The MCU's hardware watchdog, fed while openqiarad is healthy: the
	// gateway and the alarm answer (each check takes their lock), hlcamd
	// runs, and the radio is alive.
	if rc, ok := cam.(*camera.RadioClient); ok {
		wd := newMCUWatchdog(func() error {
			if alarmEngine != nil {
				alarmEngine.Snapshot()
			}
			if err := rc.RadioHealth(); err != nil {
				return err
			}
			return hlcamdRunning()
		}, logger)
		go wd.run(ctx)
		// Un binaire installé par l'OTA est adopté sur la même santé.
		go ota.ConfirmTrial(ctx, wd.health, logger)
	}

	// An order to Alarmo waits for the broker's answer: in order, but off the
	// loop that carries the siren's reports. The engine takes its own at once.
	toAlarmo := newCommandQueue(ctx)
	keypadCommand := func(cmd string, source alarm.Source) {
		if !standalone {
			toAlarmo.run(func() { _ = dispatchAlarmCommand(cmd, source) })
			return
		}
		_ = dispatchAlarmCommand(cmd, source)
	}
	forwardEvents(ctx, cam, pubs, webSrv, alarmEngine, store, keypadCommand, onSirenState, logger)
}

// alarmStateFile keeps the standalone alarm's state across reboots.
const alarmStateFile = "/data/openqiara_alarm.json"

// createCamera makes openqiarad the radio gateway. It fails while
// another process holds the charmux ports.
func createCamera(ctx context.Context, store *config.Store, webAddr string, logger *slog.Logger) camera.Client {
	c := camera.NewRadioClient(charmux.New(charmux.WithLogger(logger)), store, logger)
	if store.Get().WebEnabled() {
		c.HubAddr = func() (netip.AddrPort, error) { return hubAddr(webAddr) }
	}
	if err := c.Connect(ctx); err != nil {
		logger.Error("radio gateway unavailable", "error", err)
		return nil
	}
	return c
}

// webSrvSetAlarm updates the web server alarm state and publishes to all publishers.
func webSrvSetAlarm(state string, pubs []publisher.Publisher, ctx context.Context, logger *slog.Logger) {
	for _, p := range pubs {
		if err := p.PublishAlarmState(ctx, state); err != nil {
			logger.Error("publish alarm state failed", "error", err)
		}
	}
}

// republishSensorStates pushes the sensors' live state on an MQTT
// (re)connect. A door or motion sensor before its first report since the
// start has no state: the one retained for it on the broker, which Home
// Assistant reads back after its own restart, stays. A keypad has no state of
// its own, only its battery, reachability and temperature: always republished,
// or Home Assistant shows them unknown until the battery level changes.
func republishSensorStates(ctx context.Context, sensors []camera.Sensor, publish func(context.Context, camera.Sensor) error, logger *slog.Logger) {
	for _, s := range sensors {
		if s.Type != "KPD" && !s.StateKnown() {
			continue
		}
		if err := publish(ctx, s); err != nil {
			logger.Warn("publish sensor state failed", "id", s.ID, "error", err)
		}
	}
}

// stateAttr is a door or motion state as logged: a text handler would print
// a *bool as its address.
func stateAttr(v *bool) any {
	if v == nil {
		return "unknown"
	}
	return *v
}

// logSensorEvent only logs state fields that are meaningful for the sensor
// type: a PIR has no open/closed state.
func logSensorEvent(logger *slog.Logger, evt camera.SensorEvent, source string) {
	attrs := []any{
		"id", evt.SensorID,
		"type", evt.Sensor.Type,
	}
	switch evt.Sensor.Type {
	case "DWS":
		attrs = append(attrs, "open", stateAttr(evt.Sensor.Open))
	case "PIR":
		attrs = append(attrs, "motion", stateAttr(evt.Sensor.Motion))
	case "CAM":
		attrs = append(attrs, "human", stateAttr(evt.Sensor.Human), "pet", stateAttr(evt.Sensor.Pet))
	}
	attrs = append(attrs, "battery", evt.Sensor.Battery)
	if source != "" {
		attrs = append(attrs, "src", source)
	}
	logger.Info("sensor event", attrs...)
}

func forwardEvents(
	ctx context.Context,
	cam camera.Client,
	pubs []publisher.Publisher,
	webSrv *web.Server,
	alarmEngine *alarm.Engine,
	store *config.Store,
	dispatchCmd func(cmd string, source alarm.Source),
	onSirenState func(state string),
	logger *slog.Logger,
) {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	cameras := camSight{}

	for {
		select {
		case evt, ok := <-cam.Events():
			if !ok {
				return
			}
			if evt.Sensor.Type == "KPD" && evt.Sensor.KPDState != "" {
				action := evt.Sensor.KPDState
				logger.Info("KPD command", "id", evt.SensorID, "action", action)
				// KPD physique → source locale, délai d'armement appliqué.
				dispatchCmd(action, alarm.SourceLocal)
			} else {
				logSensorEvent(logger, evt, "")
				// Publish to MQTT/HomeKit regardless of alarm mode — sensors are
				// always exposed as binary_sensors so Alarmo (or any other
				// consumer) can react to them.
				for _, p := range pubs {
					if err := p.PublishSensorState(ctx, evt.Sensor); err != nil {
						logger.Error("publish sensor failed", "error", err)
					}
				}
				// Push the single-sensor update to SSE clients (no MCU call).
				if webSrv != nil {
					webSrv.PublishEvent("sensor", evt.Sensor)
				}
				if evt.SirenReport {
					onSirenState(evt.Sensor.SirenState)
				}
				// No local engine in alarmo mode: Alarmo has its own trigger
				// logic via HA.
				if alarmEngine != nil {
					inAlarm := sensorInAlarm(evt.Sensor)
					if evt.Sensor.Type == "CAM" {
						inAlarm = cameras.entered(evt.Sensor, detectOf(store.Get(), evt.SensorID))
					}
					alarmEngine.HandleSensorEvent(evt.SensorID, evt.Sensor.Type, inAlarm)
				}
			}
		case <-sig:
			logger.Info("shutting down")
			return
		}
	}
}

// parseListenPort extracts the numeric port from a listen address like ":8080" or "0.0.0.0:80".
func parseListenPort(addr string) int {
	// Simple split: take the last colon-separated token.
	i := len(addr) - 1
	for i >= 0 && addr[i] != ':' {
		i--
	}
	if i < 0 || i == len(addr)-1 {
		return 0
	}
	n := 0
	for _, c := range addr[i+1:] {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// alarmAdapter bridges alarm.Engine to web.AlarmProvider.
type alarmAdapter struct {
	eng *alarm.Engine
}

func (a *alarmAdapter) Snapshot() web.AlarmSnapshot {
	s := a.eng.Snapshot()
	return web.AlarmSnapshot{
		State:          string(s.State),
		ArmedAt:        s.ArmedAt,
		TriggeredBy:    s.TriggeredBy,
		PreviousState:  string(s.PreviousState),
		TimerRemaining: s.TimerRemaining,
	}
}

// HandleCommand est appelé uniquement depuis le handler web fallback (quand
// le dispatcher MQTT n'est pas câblé). Source = remote (HTTP).
func (a *alarmAdapter) HandleCommand(cmd string) { a.eng.HandleCommand(cmd, alarm.SourceRemote) }

func (a *alarmAdapter) SetTimings(arming, pending time.Duration) {
	a.eng.SetTimings(arming, pending)
}

// sensorInAlarm returns true if the sensor is currently in its "alarm" state,
// i.e. open door or motion detected.
func sensorInAlarm(s camera.Sensor) bool {
	switch s.Type {
	case "DWS":
		return s.Open != nil && *s.Open
	case "PIR":
		return s.Motion != nil && *s.Motion
	case "SRN":
		// A siren is an actuator: it never triggers the alarm by itself.
		// DomusRF sensors expose no usable tamper state (see issue #30).
		return false
	default:
		return false
	}
}
