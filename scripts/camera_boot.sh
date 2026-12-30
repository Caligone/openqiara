#!/bin/bash
# OpenQiara boot script — placed on camera at /data/boot.sh

# Keep /data/bridge in step with the camera's role. The vendor fbxupstart
# for uartboot, charmux and fbxhome all branch on this file: when present,
# uartboot flashes the MCU with hlcam02_ctrl.bin (radio exposed) and charmux
# opens the radio CTRL/PKT channels (8000-8003): the hub. When absent, the
# MCU runs the router firmware, which pairs to a hub's radio by itself: a
# satellite (#96), marked by /data/satellite.
#
# uartboot has already read it when this runs. A hub missing its bridge (an
# old install, a wiped /data) is rebooted once, so that the MCU gets the hub
# firmware. A satellite still on the hub firmware is left to openqiarad: its
# MCU must forget the hub's network first, which only that firmware can do.
if [ ! -f /data/satellite ] && [ ! -f /data/bridge ] && touch /data/bridge; then
    echo "[boot] hub booted as a satellite, rebooting at $(date -Iseconds)" >> /data/openqiarad.log
    sync; reboot; exit 0
fi

# Capture the WiFi association of this boot into /data/boot_wifi.log.
# Overwritten each boot (last-boot-only) so install issues are easy to
# inspect via SSH/serial without log rotation concerns. Runs in background
# so it doesn't delay the rest of boot.
(
    exec > /data/boot_wifi.log 2>&1
    echo "=== boot_wifi $(date -Iseconds 2>/dev/null || date) ==="
    SSID_FILE=/data/wifi_ssid
    if [ -f "$SSID_FILE" ]; then
        echo "configured SSID: $(cat $SSID_FILE)"
        echo "SSID bytes: $(wc -c < $SSID_FILE)  PASS bytes: $(wc -c < /data/wifi_pass 2>/dev/null || echo '?')"
    else
        echo "WARN: /data/wifi_ssid missing"
    fi
    # Wait up to 60s for the ssv0 interface to appear and associate.
    for i in $(seq 1 30); do
        if [ -d /sys/class/net/ssv0 ]; then
            echo "[+${i}x2s] ssv0 present"
            break
        fi
        sleep 2
    done
    if [ ! -d /sys/class/net/ssv0 ]; then
        echo "FAIL: ssv0 interface never appeared (driver ssv6x5x not loaded?)"
        exit 0
    fi
    for i in $(seq 1 30); do
        STATE=$(cat /sys/class/net/ssv0/operstate 2>/dev/null)
        IP4=$(ip -4 addr show ssv0 2>/dev/null | awk '/inet /{print $2; exit}')
        if [ "$STATE" = "up" ] && [ -n "$IP4" ]; then
            echo "[+${i}x2s] associated, ip=$IP4 state=$STATE"
            break
        fi
        sleep 2
    done
    echo "--- final state ---"
    echo "operstate: $(cat /sys/class/net/ssv0/operstate 2>/dev/null)"
    ip addr show ssv0 2>/dev/null
    echo "--- dmesg ssv6x5x tail ---"
    dmesg 2>/dev/null | grep -iE 'ssv|wlan|wifi' | tail -30
    echo "=== end ==="
) &

# Install the user's SSH authorized key from /data into /root/.ssh.
# The key comes solely from /data/ssh_authorized_keys, which the user
# provisions at flash time via `sd_setup.sh --ssh-pubkey <their key>`.
# /root lives on the read-only rootfs, so remount rw for the copy then ro.
# No key is ever embedded in this script: it must not authorize anyone
# but the operator who flashed the camera. If /data/ssh_authorized_keys
# is wiped, re-provision it from the SD (sd_setup.sh) — losing it must
# lock the camera down, not fall back to a built-in key.
if [ -f /data/ssh_authorized_keys ]; then
    mount -o remount,rw /
    mkdir -p /root/.ssh
    chmod 700 /root/.ssh
    cp /data/ssh_authorized_keys /root/.ssh/authorized_keys
    chmod 600 /root/.ssh/authorized_keys
    mount -o remount,ro /
fi

# --- wifi begin (tested by internal/mdns/bootsh_wifi_test.go)
# The dead cloud's VPN, myriadvpn, fails about a minute after the start, and
# hlconnman then loads the Wi-Fi driver again: ssv0 vanishes for a while and
# comes back as another interface (#148). hlconnmand has its own way out of a
# stalled Wi-Fi, so that link can go. fbxupstart reads the file at its start:
# this counts from the next boot on.
HLCONNMAN=${HLCONNMAN:-/etc/fbxupstart.d/hlconnman}
HLCONNMAN_NEW=${HLCONNMAN_NEW:-/etc/hlconnman.new} # same partition
wifi_keep_driver() {
    grep -q '^ *ssh_error *= *restart' "$HLCONNMAN" 2>/dev/null || return 0
    mount -o remount,rw /
    # A whole copy, then a rename: a power cut leaves one or the other. Made
    # outside of the directory, which fbxupstart watches: any file is a job.
    new="$HLCONNMAN_NEW"
    if sed '/^ *ssh_error *= *restart/d' "$HLCONNMAN" > "$new" && grep -q '^ *boot *= *start' "$new"; then
        chmod 644 "$new"
        sync
        mv "$new" "$HLCONNMAN"
    else
        rm -f "$new"
    fi
    sync
    mount -o remount,ro /
}
# --- wifi end
wifi_keep_driver

# Open all TCP/UDP ports, IPv4 only: the vendor's init turns IPv6 off on the
# Wi-Fi, and it stays so. The kernel cannot filter it, and some routers let it
# in from the Internet.
iptables -I INPUT 3 -p tcp -j ACCEPT
iptables -I INPUT 3 -p udp -j ACCEPT

# Rotate logs at boot if larger than 2M (single .old backup, no gz to save CPU).
# /data is only 19.9M; without rotation a flood of PKT raw can fill the
# partition in ~2 days and the daemon then writes into a sparse hole that
# silently swallows new lines until reboot.
rotate_log() {
    local f="$1" max=2097152
    [ -f "$f" ] || return 0
    local sz
    sz=$(wc -c < "$f" 2>/dev/null || echo 0)
    if [ "$sz" -gt "$max" ]; then
        mv -f "$f" "${f}.old"
        : > "$f"
    fi
}
rotate_log /data/openqiarad.log
# hlcamd.log is capped at runtime by the watchdog loop below: no .old kept,
# a stale one (3.6 MB from months before) filled /data (#131).
# dnsmasq/boot_debug pile up on the tiny /data partition (20 MB) — cap them
# too, or the SD fills and the camera fails to boot (reported on the forum).
rotate_log /data/dnsmasq.log
rotate_log /data/boot_debug.log

# Purge lumberjack's timestamped rotations (openqiarad-2026-...-.log) and any
# orphaned OTA binaries left on /media by past installs or manual deploys.
# Keep only: the live binary (/media/openqiarad, no suffix), its .old rollback
# and the .new pending-swap. Everything else (.bak*, .pre*, _new, .rc2upx,
# the .rollback of older releases…) is a leftover safe to remove.
rm -f /data/openqiarad-*.log 2>/dev/null
for b in /media/openqiarad /media/openqiarad.* /media/openqiarad_*; do
    [ -e "$b" ] || continue
    case "$b" in
        /media/openqiarad|/media/openqiarad.old|/media/openqiarad.new) ;;
        *) rm -f "$b" 2>/dev/null ;;
    esac
done

# Wait for charmux and MCU to be ready
sleep 10

# fbxhome, the vendor's radio daemon, must not run: openqiarad is the
# radio gateway and needs the charmux ports fbxhome would hold. fbxupstart
# may have started it already. Its state (/data/fbxhome.xml.*) stays:
# openqiarad imports the paired sensors from it at its first start.
fbxupstartctl stop fbxhome 2>/dev/null
killall fbxhome 2>/dev/null
rm -f /data/fbxhome.log /data/fbxhome.log.old
# Stop dnsmasq vendor, then start our own with two key tweaks:
#
# 1. Bind to :53 only (NOT :5353): the stock dnsmasq grabs :5353 too, which
#    collides with our HomeKit mDNS responder.
# 2. Force *.srv.home-labs.fr → 127.0.0.1 and ::1 (loopback) instead of
#    routing to the now-dead Free cloud over IPv6: what vendor code still
#    calls it (hlcamd's IntelliVision licence check, should
#    /data/iv_license go) stays on the camera.
fbxupstartctl stop dnsmasq 2>/dev/null
killall dnsmasq 2>/dev/null
sleep 2
nohup dnsmasq \
    -S /x.home-labs.fr/fd6d:7972:6961:1:: \
    --address=/srv.home-labs.fr/127.0.0.1 \
    --address=/srv.home-labs.fr/::1 \
    -S 8.8.8.8 \
    -d >> /data/dnsmasq.log 2>&1 &
sleep 3

# Activate IntelliVision (human/pet detection) by pre-populating the
# license cache. The original Qiara cloud served this token via the
# /license endpoint; with Free's shutdown the endpoint returns 400 and
# IV stays off. The magic license string below is extracted from
# libivengine.so (fcn 0xa4008) — it's a plain literal hardcoded in the
# IntelliVision engine, no signature or hash. See memory/feedback_iv_license_endpoint.md
# for the full RE writeup.
if [ ! -f /data/iv_license ]; then
    echo -n '{"result":"b1uy54f9jbHjoEeaGuam8bl7kFbu"}' > /data/iv_license
fi

# Restart hlcamd in H.264 mode: fbxupstart starts it in H.265, which iOS
# HomeKit and most browsers don't play. Stop the vendor's video services
# first (exact service names); hlsystem supervises hls-*, so it goes first
# to prevent respawn.
# fbxupstart starts hlcamd once charmux runs, which waits for the MCU: late
# when its firmware is being written (new card, new role). Stopped before
# that, hlcamd would come back and keep the video input from ours. Killed
# while it sets that input up, a second after its start, it froze the whole
# camera, which then had to be unplugged (twice on 2026-12-27): wait until
# it has run for 15 s.
proc_age() { # pid: seconds since it started, empty once gone
    _start=$(cut -d' ' -f22 "/proc/$1/stat" 2>/dev/null)
    [ -n "$_start" ] && echo $(($(cut -d. -f1 /proc/uptime) - _start / 100))
}
for i in $(seq 1 60); do
    pidof charmux >/dev/null && break
    sleep 1
done
for i in $(seq 1 30); do
    pid=$(pidof hlcamd | cut -d' ' -f1)
    age=$([ -n "$pid" ] && proc_age "$pid")
    [ "${age:-0}" -ge 15 ] && break
    # Not started 10 s after charmux: it will not.
    [ -z "$pid" ] && [ "$i" -gt 10 ] && break
    sleep 1
done
fbxupstartctl stop hlsystem 2>/dev/null
fbxupstartctl stop hls-720p 2>/dev/null
fbxupstartctl stop hls-360p 2>/dev/null
fbxupstartctl stop hls-1080p 2>/dev/null
fbxupstartctl stop hlcamd 2>/dev/null
killall hls hlcamd 2>/dev/null
# hlcamd started too soon after the previous one is killed dies at init
# (MI_VIF_SetDevAttr FAILED a0062082) and leaves the video input stuck
# until the next reboot. Wait until the old instances are really gone.
for i in $(seq 1 15); do
    pidof hlcamd >/dev/null || pidof hls >/dev/null || break
    sleep 1
done
sleep 2
# hlcamd needs the EUPID and ssv0's MAC. The Wi-Fi driver can reset during
# the boot (ssv6xxx_sdio_cleanup, around 63 s), and ssv0 vanishes for a
# while: read them again until both are there, 120 s at most (#92).
EUPID=""
MAC=""
for i in $(seq 1 60); do
    EUPID=$(cat /tmp/key.eupid 2>/dev/null)
    MAC=$(cat /sys/class/net/ssv0/address 2>/dev/null)
    [ -n "$EUPID" ] && [ -n "$MAC" ] && break
    sleep 2
done
# openqiarad reads the main stream (1080p, multicast 9600) and the
# microphone (9700). The 720p and 360p encodes fed the vendor's hls only:
# off, about a quarter of a core and 14 MB saved (measured 2026-10-10),
# person detection unaffected.
# 1080p at hlcamd's own 1 Mbit/s, unless the web page asked for more (#124).
BITRATE=""
[ -f /data/video_high_bitrate ] && BITRATE="--1080p-bitrate 4000000"
# --- hlcamd begin (tested by internal/camera/bootsh_hlcamd_test.go)
# hlcamd names who came in sight only when its tracking confidence is
# exactly 1. Measured on 2026-12-28, 7 entries out of 20 were at 0.84 or
# 0.96, people all of them: told as "something came in", they reached
# neither Home Assistant nor HomeKit. Two bytes of a copy ask for 0.5 at
# least instead (vmov.f32 s16, #1.0 → #0.5, then bne → blt). What hlcamd
# glimpses without confirming it, at 0, stays out, and so does what it is
# less than 90 % sure of. Any other hlcamd than the known one runs as it is.
HLCAMD=${HLCAMD:-/usr/bin/hlcamd}
HLCAMD_COPY=${HLCAMD_COPY:-/media/hlcamd/hlcamd} # same name: pidof, killall
HLCAMD_MD5=${HLCAMD_MD5:-856797b75ab617ba70617b3f149b1278}
HLCAMD_COPY_MD5=${HLCAMD_COPY_MD5:-448868f3bdec3a0eb5dce3f065eb3eaa}
md5_is() { [ "$(md5sum "$1" 2>/dev/null | cut -d' ' -f1)" = "$2" ]; }
# hlcamd_path prints the hlcamd to run: the copy, made or mended here, or the
# original when anything is off, or when the copy just failed to start.
hlcamd_path() {
    if [ -f "$HLCAMD_COPY.failed" ]; then
        rm -f "$HLCAMD_COPY.failed" # the next boot tries the copy again
    elif md5_is "$HLCAMD_COPY" "$HLCAMD_COPY_MD5"; then
        echo "$HLCAMD_COPY"
        return
    elif md5_is "$HLCAMD" "$HLCAMD_MD5"; then
        new="$HLCAMD_COPY.new"
        mkdir -p "${HLCAMD_COPY%/*}" && cp "$HLCAMD" "$new" &&
            printf '\266' | dd of="$new" bs=1 seek=156002 conv=notrunc 2>/dev/null &&
            printf '\272' | dd of="$new" bs=1 seek=156067 conv=notrunc 2>/dev/null &&
            chmod 755 "$new" && md5_is "$new" "$HLCAMD_COPY_MD5" &&
            mv "$new" "$HLCAMD_COPY" && echo "$HLCAMD_COPY" && return
        rm -f "$new"
    fi
    echo "$HLCAMD"
}
# --- hlcamd end

if [ -n "$EUPID" ] && [ -n "$MAC" ]; then
    HLCAMD_RUN=$(hlcamd_path)
    "$HLCAMD_RUN" -d 75 --iv-detection 1 \
        --flip-flop-detect 1 --eupid "$EUPID" --mac "$MAC" --use-h264 --no-720p --no-360p $BITRATE \
        >> /data/hlcamd.log 2>&1 &
    if [ "$HLCAMD_RUN" = "$HLCAMD_COPY" ]; then
        # Dead at its start: the MCU watchdog restarts the camera, on the
        # original this time.
        (
            sleep 20
            pidof hlcamd >/dev/null && exit
            touch "$HLCAMD_COPY.failed"
            echo "[boot] patched hlcamd did not start, back to the original at the next boot" >> /data/openqiarad.log
        ) &
    fi
else
    # In openqiarad's log, kept across reboots: without hlcamd, its health
    # fails and the MCU watchdog restarts the camera.
    MISSING=""
    [ -n "$EUPID" ] || MISSING="$MISSING /tmp/key.eupid"
    [ -n "$MAC" ] || MISSING="$MISSING ssv0's MAC"
    echo "[boot] hlcamd not started, still missing after 120 s:$MISSING" >> /data/openqiarad.log
fi
sleep 2
# hls, the vendor's segmenter, stays off: openqiarad serves the HLS of
# the web view itself (internal/hlsserver), from what hlcamd multicasts.

# --- ota begin (tested by internal/ota/bootsh_trial_test.go)
# OTA swap and trial (internal/ota/auto.go). openqiarad stages the new binary
# on /media, keeps the old one in /media/openqiarad.old, writes
# /data/ota_pending (staged path) and /data/ota_pending_tag, and reboots.
#
# ota_swap, at boot: nothing holds /data/openqiarad open, so the inode frees
# and /data has room. A copy of the wrong size puts the old binary back and
# marks the tag failed, or the auto-update would retry it every 6 h. A good
# one starts a trial: /data/ota_trial holds the tag.
#
# ota_launch, before every start of openqiarad: on trial, one line more in
# ota_trial. Past 4 starts without openqiarad confirming (40 min up, healthy),
# roll back: old binary, old boot.sh, tag in ota_failed, reboot so both
# start together. Starts, not exits, and on disk: a binary that stays up but
# fails its health stops feeding the MCU watchdog, which reboots the camera.
# 4: openqiarad exits once at a normal start while the radio is not free.
OTA_DATA=${OTA_DATA:-/data}
OTA_MEDIA=${OTA_MEDIA:-/media}

ota_copy() { # src dst: copy, check the size, make it executable
    _want=$(wc -c < "$1")
    rm -f "$2"
    cp "$1" "$2" && [ "$(wc -c < "$2")" = "$_want" ] && chmod 755 "$2"
}

# ota_restore tag: the old binary and the old boot.sh back, the tag in
# ota_failed ("unknown" if lost: the auto-update then stops, see auto.go).
# boot.sh is running: replace it by rename, never rewrite it in place.
ota_restore() {
    ota_copy "$OTA_MEDIA/openqiarad.old" "$OTA_DATA/openqiarad" || return 1
    if [ -f "$OTA_DATA/boot.sh.old" ] && cp "$OTA_DATA/boot.sh.old" "$OTA_DATA/boot.sh.tmp"; then
        chmod 755 "$OTA_DATA/boot.sh.tmp" && mv -f "$OTA_DATA/boot.sh.tmp" "$OTA_DATA/boot.sh"
    fi
    echo "${1:-unknown}" > "$OTA_DATA/ota_failed"
}

ota_swap() {
    if [ -f "$OTA_DATA/ota_pending" ]; then
        _staged=$(cat "$OTA_DATA/ota_pending")
        _tag=$(cat "$OTA_DATA/ota_pending_tag" 2>/dev/null)
        if [ -f "$_staged" ]; then
            sync
            if ota_copy "$_staged" "$OTA_DATA/openqiarad"; then
                echo "${_tag:-unknown}" > "$OTA_DATA/ota_trial"
                echo "[ota] swapped to $_tag at $(date -Iseconds), on trial" >> "$OTA_DATA/openqiarad.log"
            else
                echo "[ota] swap to $_tag FAILED (size mismatch), back to the old binary at $(date -Iseconds)" >> "$OTA_DATA/openqiarad.log"
                ota_restore "$_tag"
            fi
            rm -f "$_staged"
        fi
        rm -f "$OTA_DATA/ota_pending"
    fi
    # Always: a tag left by an older boot.sh (downgrade) must not stick to
    # the next install.
    rm -f "$OTA_DATA/ota_pending_tag"
    sync
}

ota_launch() {
    [ -f "$OTA_DATA/ota_trial" ] || return 0
    echo start >> "$OTA_DATA/ota_trial"
    sync
    # The tag line, then one line per start.
    [ "$(wc -l < "$OTA_DATA/ota_trial")" -gt 5 ] || return 0
    _tag=$(sed -n 1p "$OTA_DATA/ota_trial")
    echo "[ota] trial of $_tag failed, rolling back at $(date -Iseconds)" >> "$OTA_DATA/openqiarad.log"
    if [ ! -f "$OTA_MEDIA/openqiarad.old" ]; then
        echo "[ota] no old binary to roll back to, keeping $_tag" >> "$OTA_DATA/openqiarad.log"
        rm -f "$OTA_DATA/ota_trial"
        return 0
    fi
    if ! ota_restore "$_tag"; then
        echo "[ota] rollback copy FAILED at $(date -Iseconds)" >> "$OTA_DATA/openqiarad.log"
        return 0
    fi
    rm -f "$OTA_DATA/ota_trial"
    sync
    reboot
    sleep 60 # reboot returns at once: do not start the old binary meanwhile
}
# --- ota end

ota_swap

# Start openqiarad on port 80 (default HTTP, so http://openqiara.local works
# directly without a port in the URL). openqiarad is the radio gateway:
# it serves the sensors and publishes to HA/MQTT/HomeKit.
#
# -log active la rotation interne lumberjack (1 MB par fichier, 3 backups
# = ~4 MB max). Le watchdog ci-dessous reste comme filet de sécurité au
# cas où lumberjack se planterait (cap dur à 4 MB par fichier).
#
# Restarted when it exits: it is the radio gateway, nothing else serves the
# sensors. It exits when the radio is not free yet (fbxhome still letting
# go of it) or on a crash; to deploy, replace the binary and kill it.
(
    while :; do
        ota_launch
        /data/openqiarad -web :80 -log /data/openqiarad.log >/dev/null 2>&1
        echo "[boot] openqiarad exited ($?) at $(date -Iseconds), restarting" >> /data/openqiarad.log
        sleep 10
    done
) &

# Stop the vendor watchdog from rebooting the camera every ~12 h 06.
# watchdog_mcu keeps the MCU's 15-minute hardware watchdog fed only while
# the Free cloud VPN exchanged keys within its timeout, 43200 s by default
# (RE 2026-10-02): the cloud is dead, so 12 h after boot it stops and the
# MCU powers the camera off. set_timeout raises that limit (~63 years);
# its other checks (hlcamd alive, services up) still apply. watchdog_mcu
# starts once myriadvpn is up, hence the retries.
(
    for i in $(seq 1 30); do
        fbxbusctl call watchdog_mcu set_timeout 2000000000 >/dev/null 2>&1 && break
        sleep 10
    done
) &

# hlcamd starts paused: openqiarad resumes its streams, or keeps them
# paused while the privacy shutter is closed.

# Watchdog: hlsystem can respawn and relaunch hls-720p/360p/1080p in H.265,
# which conflicts with our H.264 pipeline, and fbxhome would take the radio
# back. Poll every 30s and stop any stock service that came back up. Same loop also enforces a hard
# log-size cap (4M) so /data never fills up between reboots.
(
    while :; do
        sleep 30
        # The dead cloud's services too, myriadvpn only once openqiarad
        # feeds the MCU's watchdog (watchdog_mcu stopped): while
        # watchdog_mcu runs, myriadvpn down means a reboot.
        # nginx-pub fronted fbxhome's API for the app (all its upstreams are
        # gone) and cron restarts it every midnight: kept stopped too.
        # hl-event-collectd: openqiarad serves its name on fbxbus; alive,
        # it would keep hlcamd's direct (p2p) link.
        cloud="downloader srt-daemon nginx-pub hl-event-collectd"
        pidof watchdog_mcu >/dev/null || cloud="$cloud myriadvpn"
        for svc in hlsystem hls-720p hls-360p hls-1080p fbxhome $cloud; do
            if fbxupstartctl status "$svc" 2>/dev/null | grep -qE 'start(ed|ing)'; then
                fbxupstartctl stop "$svc" 2>/dev/null
                echo "[watchdog] stopped $svc at $(date -Iseconds)" >> /data/openqiarad.log
            fi
        done
        # openqiarad + hlcamd are launched with `>>` (O_APPEND), so a
        # truncate-in-place makes the next write land at the new EOF.
        # 2M cap each leaves headroom on the 16M /data for everything else.
        for f in /data/openqiarad.log /data/hlcamd.log; do
            [ -f "$f" ] || continue
            sz=$(wc -c < "$f" 2>/dev/null || echo 0)
            if [ "$sz" -gt 2097152 ]; then
                : > "$f"
            fi
        done
        # boot_debug.log (native SIGHUP flood) is NOT ours and its writer
        # keeps a raw fd on the inode: verified 2026-09-13 that after `mv` it
        # keeps appending to the renamed file at the old offset, and after
        # truncate it punches a sparse hole. Neither is safe at runtime, so
        # we leave it to the boot-time rotate_log pass (its writer gets a
        # fresh fd only at boot). We just kill the *.old left behind, dead
        # weight that alone can fill /data.
        rm -f /data/boot_debug.log.old /data/dnsmasq.log.old /data/hlcamd.log.old 2>/dev/null
    done
) &

# User hook, run last: local tweaks (firewall rules…) live in
# /data/post_boot.sh, which updates never touch, unlike this file.
# See docs/install.md § « Personnaliser le boot ».
[ -f /data/post_boot.sh ] && sh /data/post_boot.sh >> /data/post_boot.log 2>&1
