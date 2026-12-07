#!/usr/bin/env bash
set -euo pipefail

# ==============================================================================
# Debian NAS 1-Click Installer (Target: Debian 13 Trixie)
# Installs OpenZFS, Samba, NFS Kernel Server, Rclone, hd-idle and nasd Daemon
# ==============================================================================

if [ "$EUID" -ne 0 ]; then
  echo "[-] Bitte als root ausführen (sudo ./install.sh)"
  exit 1
fi

# Debian 13 (Trixie) dmesg-Spam-Unterdrückung für Bare-Metal-Server:
# 1. systemd-ssh-generator wirft ohne VM-VSOCK bei jedem daemon-reload "Failed to query local AF_VSOCK CID"
mkdir -p /etc/systemd/system-generators
if [ ! -e /dev/vsock ] && [ ! -L /etc/systemd/system-generators/systemd-ssh-generator ]; then
  ln -sf /dev/null /etc/systemd/system-generators/systemd-ssh-generator || true
fi
# 2. systemd-sysv-generator warnt bei jedem daemon-reload über das veraltete SysV-Skript /etc/init.d/openipmi
if [ -f /etc/init.d/openipmi ] && [ ! -f /lib/systemd/system/openipmi.service ] && [ ! -f /usr/lib/systemd/system/openipmi.service ] && [ ! -f /etc/systemd/system/openipmi.service ]; then
  cat << 'EOF' > /etc/systemd/system/openipmi.service
[Unit]
Description=OpenIPMI Driver Initialization
After=network.target

[Service]
Type=forking
ExecStart=/etc/init.d/openipmi start
ExecStop=/etc/init.d/openipmi stop
RemainAfterExit=yes

[Install]
WantedBy=multi-user.target
EOF
fi

echo "[+] 1/6: Debian Repositories aktualisieren (contrib & non-free-firmware)..."
apt-get update
apt-get install -y curl wget git

# Ensure contrib & non-free-firmware are active (Standard debian.sources or sources.list)
if [ -f /etc/apt/sources.list.d/debian.sources ]; then
  sed -i 's/^Components: .*/Components: main contrib non-free non-free-firmware/' /etc/apt/sources.list.d/debian.sources || true
fi
if [ -f /etc/apt/sources.list ]; then
  sed -i 's/main$/main contrib non-free non-free-firmware/' /etc/apt/sources.list || true
  sed -i 's/main contrib$/main contrib non-free non-free-firmware/' /etc/apt/sources.list || true
fi

echo "[+] 2/6: Kern-Pakete installieren (OpenZFS, Samba, NFS, hd-idle, smartmontools, fio, rclone)..."
apt-get update

# Check if ZFS is already installed (e.g. Proxmox VE native ZFS)
ZFS_PKG="zfsutils-linux"
if ! command -v zpool &>/dev/null; then
  ZFS_PKG="zfs-dkms zfsutils-linux"
fi

DEBIAN_FRONTEND=noninteractive apt-get install -y \
  $ZFS_PKG \
  samba \
  smbclient \
  nfs-kernel-server \
  rpcbind \
  psmisc \
  hdparm \
  sdparm \
  sg3-utils \
  smartmontools \
  gdisk \
  parted \
  util-linux \
  fio \
  rclone \
  golang-go

# Rclone bare-metal Installation sicherstellen (offizielles Skript für neueste Features)
if ! command -v rclone &>/dev/null; then
  echo "[+] Installiere Rclone bare-metal..."
  curl -fsSL https://rclone.org/install.sh | bash || true
fi
mkdir -p /root/.config/rclone /etc/nas
chmod 0700 /root/.config/rclone /etc/nas

# Optional hardware & Windows 10/11 Network Discovery (wsdd2 for Trixie, wsdd for older Debian) tools
DEBIAN_FRONTEND=noninteractive apt-get install -y wsdd2 || DEBIAN_FRONTEND=noninteractive apt-get install -y wsdd || DEBIAN_FRONTEND=noninteractive apt-get install -y wsdd-server || true
DEBIAN_FRONTEND=noninteractive apt-get install -y hd-idle || true

echo "[+] 3/6: System-Optimierungen für HDD-Standby & ZFS..."
# 0. Gruppe nasusers für Samba/NAS-Speicherzugriffe anlegen
groupadd -f nasusers || true

# 1. Samba conf.d Ordner & Master-Include (/etc/samba/nas-shares.conf) erstellen
# Hinweis: Samba unterstützt KEINE Wildcards (*.conf) bei "include =", daher wird /etc/samba/nas-shares.conf
# direkt in der [global]-Sektion eingebunden (nicht am Dateiende, wo es von [printers] geschluckt wird).
mkdir -p /etc/samba/conf.d
touch /etc/samba/nas-shares.conf
chmod 0644 /etc/samba/nas-shares.conf

if [ -f /etc/samba/smb.conf ]; then
  # Alte/doppelte NAS-Includes und Kommentarzeilen entfernen
  sed -i '/# Dynamic Debian NAS shares include/d' /etc/samba/smb.conf || true
  sed -i -E '/^[[:space:]]*include[[:space:]]*=[[:space:]]*\/etc\/samba\/conf\.d\/\*\.conf/d' /etc/samba/smb.conf || true
  sed -i -E '/^[[:space:]]*include[[:space:]]*=[[:space:]]*\/etc\/samba\/nas-shares\.conf/d' /etc/samba/smb.conf || true

  # Direkt in die [global]-Sektion einfügen (nicht ans Dateiende, wo [printers]/[print$] es schlucken)
  if grep -q "^\[global\]" /etc/samba/smb.conf; then
    awk '
      BEGIN { inserted = 0 }
      {
        print $0
        if (!inserted && $0 ~ /^\[global\][[:space:]]*$/) {
          print "   # Dynamic Debian NAS shares include"
          print "   include = /etc/samba/nas-shares.conf"
          inserted = 1
        }
      }
    ' /etc/samba/smb.conf > /etc/samba/smb.conf.tmp && mv -f /etc/samba/smb.conf.tmp /etc/samba/smb.conf
  else
    cat << 'EOF' > /etc/samba/smb.conf
[global]
   workgroup = WORKGROUP
   server string = %h (Debian NAS)
   server role = standalone server
   map to guest = Bad User
   usershare allow guests = yes
   browseable = yes
   change notify = yes
   kernel change notify = yes
   ea support = yes
   # Dynamic Debian NAS shares include
   include = /etc/samba/nas-shares.conf
EOF
  fi
fi

systemctl restart smbd nmbd || true
systemctl enable --no-reload --now wsdd2 2>/dev/null || systemctl enable --no-reload --now wsdd 2>/dev/null || systemctl enable --no-reload --now wsdd-server 2>/dev/null || true
systemctl restart wsdd2 2>/dev/null || systemctl restart wsdd 2>/dev/null || systemctl restart wsdd-server 2>/dev/null || true

# 2. NFS Exports Ordner & Dienste aktivieren
mkdir -p /etc/exports.d
systemctl enable --no-reload --now rpcbind 2>/dev/null || true
systemctl enable --no-reload --now nfs-kernel-server 2>/dev/null || true

# 3. Config-Verzeichnis für nasd (restriktive Rechte 0700)
mkdir -p /etc/nas
chmod 0700 /etc/nas

# 4. hd-idle Spindown nach 30 Minuten (1800 Sekunden) mit '-c ata' (SAT ATA Standby statt SCSI Stop Unit für LSI SAS HBAs) aktivieren
# Bestehende Benutzer-Konfiguration bei Re-Run nicht überschreiben
if [ ! -f /etc/default/hd-idle ]; then
  cat << 'EOF' > /etc/default/hd-idle
# hd-idle default configuration
START_HD_IDLE=true
HD_IDLE_OPTS="-i 1800 -c ata -l /var/log/hd-idle.log"
EOF
fi
systemctl enable --no-reload --now hd-idle 2>/dev/null || true
systemctl restart hd-idle 2>/dev/null || true

# 5. smartmontools / smartd mit -n idle / -n standby (Festplatten in Standby & EPC nicht aufwecken)
if [ -f /etc/smartd.conf ]; then
  if grep -q "^DEVICESCAN" /etc/smartd.conf; then
    sed -i 's/^DEVICESCAN\(.*\) -n [a-z0-9,]*/DEVICESCAN\1/' /etc/smartd.conf || true
    if ! grep -q -- "-n idle" /etc/smartd.conf && ! grep -q -- "-n standby" /etc/smartd.conf; then
      sed -i 's/^DEVICESCAN\(.*\)/DEVICESCAN\1 -n idle/' /etc/smartd.conf || true
    fi
  fi
fi
systemctl enable --no-reload --now smartd 2>/dev/null || systemctl enable --no-reload --now smartmontools 2>/dev/null || true

# 6. ZFS Spindown-Sicherheit: SCSI/SATA Device Timeout auf 180s, allow_restart=1 & zfs_vdev_failfast_mask=0 setzen (LSI HBA 'Not Ready' Fix) & ZFS failmode=wait erzwingen
rm -f /etc/udev/rules.d/99-zfs-spindown-timeout.rules 2>/dev/null || true
cat << 'EOF' > /etc/udev/rules.d/99-hdd-timeout.rules
ACTION=="add|change", SUBSYSTEM=="block", KERNEL=="sd[a-z]", ATTR{device/timeout}="180", ATTR{device/allow_restart}="1"
EOF
udevadm control --reload-rules 2>/dev/null || true
udevadm trigger 2>/dev/null || true
for d in /sys/block/sd*/device/timeout; do [ -f "$d" ] && echo 180 > "$d" 2>/dev/null || true; done
for r in /sys/block/sd*/device/allow_restart; do [ -f "$r" ] && echo 1 > "$r" 2>/dev/null || true; done
for sr in /sys/class/scsi_disk/*/allow_restart; do [ -f "$sr" ] && echo 1 > "$sr" 2>/dev/null || true; done
if [ -f /sys/module/zfs/parameters/zfs_vdev_failfast_mask ]; then
  echo 0 > /sys/module/zfs/parameters/zfs_vdev_failfast_mask 2>/dev/null || true
fi

# 7. Host-Inotify-Limits erhöhen (wichtig für Docker Bind-Mounts wie Paperless-ngx / Immich + SMB-Events)
cat << 'EOF' > /etc/sysctl.d/99-debian-nas-inotify.conf
# Managed by Debian NAS - ensure Docker/Paperless/SMB host inotify events remain reliable
fs.inotify.max_user_watches = 1048576
fs.inotify.max_user_instances = 1024
fs.inotify.max_queued_events = 65536
EOF
sysctl -p /etc/sysctl.d/99-debian-nas-inotify.conf 2>/dev/null || true
mkdir -p /etc/modprobe.d
if [ -f /etc/modprobe.d/zfs.conf ]; then
  if ! grep -q "zfs_vdev_failfast_mask" /etc/modprobe.d/zfs.conf; then
    echo "options zfs zfs_vdev_failfast_mask=0" >> /etc/modprobe.d/zfs.conf
  fi
else
  echo "options zfs zfs_vdev_failfast_mask=0" > /etc/modprobe.d/zfs.conf
fi
if command -v zpool >/dev/null 2>&1; then
  for p in $(zpool list -H -o name 2>/dev/null); do
    cur_failmode="$(zpool get -H -o value failmode "$p" 2>/dev/null || true)"
    if [ "$cur_failmode" != "wait" ]; then
      zpool set failmode=wait "$p" 2>/dev/null || true
    fi
  done
fi

# 7. SATA Link Power Management (ALPM) auf max_performance für fehlerfreien Standby-Wakeup
for i in /sys/class/scsi_host/host*/link_power_management_policy; do
  [ -f "$i" ] && echo max_performance > "$i" 2>/dev/null || true
done

# 8. Globale APM- & EPC-Deaktivierung im Autostart (@reboot Cronjob) gegen Firmware-Wakeups (z. B. WD 30-Minuten-Timer & Seagate EPC, inkl. -d sat für LSI 9500-8i)
CRON_CMD='@reboot for dev in /dev/sd[a-z]; do /usr/sbin/smartctl -s apm,off $dev 2>/dev/null || /usr/sbin/smartctl -d sat -s apm,off $dev 2>/dev/null || true; which sdparm >/dev/null 2>&1 && sdparm --flexible --set=STANDBY=0 $dev 2>/dev/null || true; done'
(crontab -l 2>/dev/null | grep -Fv "/usr/sbin/smartctl -s apm,off" || true; echo "$CRON_CMD") | crontab -
systemctl enable --no-reload --now cron 2>/dev/null || true
# Sofortige Anwendung auf alle vorhandenen Block-Devices
for dev in /dev/sd[a-z]; do
  if [ -e "$dev" ]; then
    /usr/sbin/smartctl -s apm,off "$dev" 2>/dev/null || /usr/sbin/smartctl -d sat -s apm,off "$dev" 2>/dev/null || true
    if command -v sdparm >/dev/null 2>&1; then
      sdparm --flexible --set=STANDBY=0 "$dev" 2>/dev/null || true
      sdparm --flexible --clear=SCT "$dev" 2>/dev/null || true
    fi
  fi
done

echo "[+] 4/6: Debian NAS Daemon unter /opt/debian-nas einrichten & kompilieren..."
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_ROOT="$(dirname "$SCRIPT_DIR")"
INSTALL_DIR="/opt/debian-nas"

mkdir -p "$INSTALL_DIR/bin"

# Falls das Skript außerhalb von /opt/debian-nas aufgerufen wurde, komplettes Projekt inkl. .git nach /opt/debian-nas synchronisieren
if [ "$PROJECT_ROOT" != "$INSTALL_DIR" ]; then
  cp -a "$PROJECT_ROOT/." "$INSTALL_DIR/"
fi

cd "$INSTALL_DIR/backend"
# Statische Linux-Binary atomar bauen (verhindert ETXTBSY bei laufendem nasd) und Symlink nach /usr/local/bin/nasd setzen
CGO_ENABLED=0 go build -ldflags="-s -w" -o "$INSTALL_DIR/bin/nasd.new" ./cmd/nasd
chmod +x "$INSTALL_DIR/bin/nasd.new"
mv -f "$INSTALL_DIR/bin/nasd.new" "$INSTALL_DIR/bin/nasd"
ln -sf "$INSTALL_DIR/bin/nasd" /usr/local/bin/nasd

echo "[+] 5/6: ZFS Kernel-Modul laden..."
modprobe zfs || true

echo "[+] 6/6: Systemd Service einrichten & aktivieren..."
cp "$INSTALL_DIR/debian/nasd.service" /etc/systemd/system/nasd.service
systemctl daemon-reload
systemctl enable nasd.service
systemctl restart nasd.service

IP_ADDR=$(hostname -I | awk '{print $1}')
echo ""
echo "=========================================================================="
echo "  [SUCCESS] Debian NAS erfolgreich installiert und gestartet!"
echo "  Web-Oberfläche erreichbar unter: http://${IP_ADDR}:8080"
echo "=========================================================================="
