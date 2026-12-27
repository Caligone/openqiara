package main

import (
	"log/slog"
	"os"
	"os/exec"
	"time"

	"github.com/caligone/openqiara/internal/ota"
)

// newUpdater installe les releases, sur le hub comme sur une caméra
// satellite.
//
// À la fin d'une install, on NE swappe PAS le binaire à chaud. Le process
// courant tient /data/openqiarad par inode (rm ne libère pas l'espace tant
// qu'on vit) et /data est trop plein pour deux binaires. On dépose donc un
// marqueur ota_pending (chemin du binaire staged) et on reboote : boot.sh
// applique le swap au démarrage suivant, FD libre et espace dispo. Plus
// robuste qu'un SIGTERM + relance (qui dépendait d'un shutdown propre et
// d'un re-bind du port :80).
//
// Le tag va dans ota_pending_tag : boot.sh le recopie dans ota_trial, puis
// dans ota_failed si le nouveau binaire ne passe pas son essai.
//
// Jamais de reboot tant que busy (alarme pas désarmée, ou état inconnu),
// install manuelle comprise.
func newUpdater(busy func() bool, logger *slog.Logger) (*ota.Client, *ota.Installer) {
	reboot := func() {
		ota.AwaitIdle(busy, logger)
		logger.Info("OTA staged — rebooting to apply")
		_ = exec.Command("reboot").Run()
	}
	client := ota.NewClient(BuildInfo(), logger)
	var installer *ota.Installer
	installer = ota.NewInstaller(client, ota.DefaultInstallConfig(), func() {
		st := installer.Status()
		if st.StagedAt == "" {
			logger.Error("OTA onComplete: no staged path — aborting swap")
			return
		}
		if err := os.WriteFile(ota.PendingTagPath, []byte(st.Version+"\n"), 0644); err != nil {
			logger.Error("OTA: write pending tag failed", "error", err)
			return
		}
		if err := os.WriteFile(ota.PendingMarkerPath, []byte(st.StagedAt+"\n"), 0644); err != nil {
			logger.Error("OTA: write pending marker failed", "error", err)
			return
		}
		time.Sleep(500 * time.Millisecond) // laisse l'UI poller le status final
		reboot()
	})
	// Une install stagée au démarrage : le process précédent est mort en
	// attendant le désarmement. On reprend l'attente.
	if _, err := os.Stat(ota.PendingMarkerPath); err == nil {
		go reboot()
	}
	return client, installer
}
