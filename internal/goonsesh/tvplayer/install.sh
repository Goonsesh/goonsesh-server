#!/bin/bash
# GoonseshTV on a television: installs goonsesh-tv on a Raspberry Pi (Raspberry Pi OS, Debian,
# Ubuntu) and starts it on every boot, full screen on the HDMI screen, no desktop needed.
#
#   curl -fsSL __GOONSESH_SERVER__/goonsesh/device/install.sh | sudo bash -s -- <device key>
#
# The device key comes from goonsesh.com (My Library -> GoonseshTV -> TV devices). The Pi then
# plays the channels of the Goonsesh Server at __GOONSESH_SERVER__.
#
# Uninstall:  curl -fsSL __GOONSESH_SERVER__/goonsesh/device/install.sh | sudo bash -s -- --uninstall
set -euo pipefail

SERVER="__GOONSESH_SERVER__"
KEY="${1:-}"
PROGRAM=/usr/local/bin/goonsesh-tv
CONFIG=/etc/default/goonsesh-tv
UNIT=/etc/systemd/system/goonsesh-tv.service

say() { printf '\033[1;35m[goonsesh-tv]\033[0m %s\n' "$*"; }

if [ "$(id -u)" -ne 0 ]; then
    echo "Run it with sudo: curl -fsSL $SERVER/goonsesh/device/install.sh | sudo bash -s -- <device key>" >&2
    exit 1
fi

if [ "$KEY" = "--uninstall" ]; then
    systemctl disable --now goonsesh-tv 2>/dev/null || true
    rm -f "$UNIT" "$PROGRAM" "$CONFIG" /etc/NetworkManager/conf.d/goonsesh-tv-wifi.conf
    systemctl daemon-reload
    systemctl enable --now getty@tty1 2>/dev/null || true
    say "Removed. (mpv stays installed: sudo apt remove mpv)"
    exit 0
fi

if [ -z "$KEY" ]; then
    echo "The device key is missing. Make one on goonsesh.com: My Library -> GoonseshTV -> TV devices." >&2
    exit 1
fi

# The user the TV runs as: whoever ran sudo, else pi.
RUN_AS="${SUDO_USER:-}"
if [ -z "$RUN_AS" ] || [ "$RUN_AS" = "root" ]; then
    RUN_AS="$(getent passwd 1000 | cut -d: -f1 || true)"
fi
RUN_AS="${RUN_AS:-pi}"

say "Installing mpv (the player)…"
apt-get update -qq
DEBIAN_FRONTEND=noninteractive apt-get install -y -qq mpv python3 >/dev/null

say "Fetching goonsesh-tv from $SERVER…"
curl -fsSL "$SERVER/goonsesh/device/goonsesh-tv" -o "$PROGRAM"
chmod 755 "$PROGRAM"

say "Checking the key with your Goonsesh Server…"
if ! curl -fsS -o /dev/null -H "X-Goonsesh-Device: $KEY" "$SERVER/goonsesh/device/tv"; then
    echo "The server did not accept the key (or is not reachable at $SERVER). Make a new one on goonsesh.com." >&2
    exit 1
fi

# What this Pi plays by itself, and what the server transcodes for it (H.264, at most 1080p).
MODEL="$(tr -d '\0' < /proc/device-tree/model 2>/dev/null || true)"
case "$MODEL" in
    *"Raspberry Pi 4"*|*"Raspberry Pi 5"*|*"Compute Module 4"*|*"Compute Module 5"*)
        TRANSCODE=auto; MAX_HEIGHT=1080; CODECS=h264,hevc; MPV_ARGS="" ;;
    *"Raspberry Pi"*)
        # A Pi 3, 2 or Zero 2: H.264 up to 1080p in hardware, nothing else. Its GPU is what runs
        # short: measured on a Pi 3 (Raspberry Pi OS, Debian 13, mpv 0.40) with 1080p H.264,
        # drawing a 1080p screen dropped 66-73% of the frames whether the picture came back
        # through the CPU (v4l2m2m-copy) or straight from the decoder (drmprime); a 720p screen
        # (the TV scales it up) straight from the decoder dropped 1%. mpv's own choice for the
        # decoder's frames (drmprime-overlay, a display plane of their own) left the screen black.
        TRANSCODE=auto; MAX_HEIGHT=1080; CODECS=h264
        MPV_ARGS="--hwdec=v4l2m2m-copy --drm-mode=1280x720@60"
        if mpv --gpu-hwdec-interop=help 2>/dev/null | grep -qE '^[[:space:]]+drmprime[[:space:]]*$'; then
            MPV_ARGS="--hwdec=v4l2m2m --gpu-hwdec-interop=drmprime --drm-mode=1280x720@60"
        fi
        if mpv --profile=help 2>/dev/null | grep -qE '^[[:space:]]+fast([[:space:]]|$)'; then
            MPV_ARGS="$MPV_ARGS --profile=fast"
        fi ;;
    *)
        TRANSCODE=never; MAX_HEIGHT=1080; CODECS=h264,hevc; MPV_ARGS="" ;;
esac
if [ "$TRANSCODE" = auto ]; then
    say "${MODEL}: ${CODECS} up to ${MAX_HEIGHT}p plays as it is, everything else your server transcodes for it."
else
    say "The files play as they are (GOONSESH_TRANSCODE in $CONFIG changes that)."
fi

cat > "$CONFIG" <<CONF
# goonsesh-tv: what the TV plays (sudo systemctl restart goonsesh-tv after a change)
GOONSESH_SERVER=$SERVER
GOONSESH_KEY=$KEY
# A channel's id to start on; empty: the last one watched.
GOONSESH_CHANNEL=
# never: the files as they are. always: the server transcodes everything to H.264.
# auto: a file in GOONSESH_DIRECT_CODECS up to GOONSESH_MAX_HEIGHT as it is, the rest transcoded.
GOONSESH_TRANSCODE=$TRANSCODE
GOONSESH_MAX_HEIGHT=$MAX_HEIGHT
GOONSESH_DIRECT_CODECS=$CODECS
# More mpv options, e.g. --audio-device=alsa/hdmi:CARD=vc4hdmi,DEV=0 when the sound is not on HDMI
GOONSESH_MPV_ARGS=$MPV_ARGS
CONF
chmod 600 "$CONFIG"
chown "$RUN_AS" "$CONFIG"

# Picture and sound without a desktop: the TV's console (tty1) is the player's, keyboard included.
for group in video render audio input; do
    if getent group "$group" >/dev/null; then usermod -a -G "$group" "$RUN_AS"; fi
done

cat > "$UNIT" <<UNIT
[Unit]
Description=GoonseshTV
After=network-online.target sound.target
Wants=network-online.target
Conflicts=getty@tty1.service
After=getty@tty1.service

[Service]
User=$RUN_AS
EnvironmentFile=$CONFIG
ExecStart=$PROGRAM
Restart=always
RestartSec=5
StandardInput=tty
StandardOutput=tty
StandardError=journal
TTYPath=/dev/tty1
TTYReset=yes
TTYVHangup=yes

[Install]
WantedBy=multi-user.target
UNIT

# Wi-Fi without power saving: it naps between packets, and a stream stalls (a Pi 3 lost its
# connection for a minute). From the next start of the network on.
if [ -d /etc/NetworkManager/conf.d ]; then
    printf '[connection]\nwifi.powersave = 2\n' > /etc/NetworkManager/conf.d/goonsesh-tv-wifi.conf
    nmcli general reload conf 2>/dev/null || true
fi

systemctl daemon-reload
systemctl disable getty@tty1 2>/dev/null || true
systemctl enable goonsesh-tv >/dev/null

# A desktop would hold the screen: the Pi starts to the console instead (it is a TV now).
if [ "$(systemctl get-default)" = "graphical.target" ]; then
    systemctl set-default multi-user.target >/dev/null
    say "The Pi starts without its desktop from now on (sudo systemctl set-default graphical.target undoes it)."
    say "Done. Restart the Pi: sudo reboot"
else
    systemctl restart goonsesh-tv
    say "Done — GoonseshTV is on the TV, and starts with the Pi from now on."
fi
say "Change the channel with a keyboard: Up / Down or 1-9. Logs: journalctl -u goonsesh-tv -f"
