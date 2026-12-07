# Debian NAS (Debian 13 "Trixie" + Go + HTMX)

<div align="center">

| [🇩🇪 Tab 1: Deutsch](#-deutsch) | [🇬🇧 Tab 2: English](#-english) | [📄 Dedicated File: README.en.md](README.en.md) |
| :---: | :---: | :---: |

</div>

---

<div id="-deutsch"></div>

# 🇩🇪 Deutsch

Ein kompromisslos schnelles, leichtgewichtiges NAS-Betriebssystem-Frontend und Daemon auf Basis von **Debian 13 (Trixie)**, nativer **OpenZFS**-Speicherarchitektur, **Samba**, **NFS** und **Rclone** – entwickelt für maximale Performance, intuitive Konfiguration und **echten, funktionierenden HDD-Standby**.

[➡️ Switch to English documentation](#-english)

---

## Highlights (DE)

* **OpenMediaVault 6 / 7 Dark Dashboard Design (Frei anpassbar per Drag & Drop):**
  * **Authentisches OMV-Designsystem:** Markante blaue Menüleiste (`#008be5`), dunkle Seitenleiste (`#181818`), Breadcrumb-Navigation (`🏠 | Dashboard`) und responsives Kachel-Layout.
  * **Frei konfigurierbares Dashboard (`1–4 Spalten` & `Thematisch`):** Direkt im Dashboard variabel zwischen **1, 2, 3 oder 4 Kacheln nebeneinander (`1x–4x`)** sowie zwischen **Spalten-Ansicht** und **thematischen Sektionen** (eigene Gruppennamen, 6 Akzentfarben, **1–4 Spalten** Breite pro Gruppe) umschaltbar. Alle 11 Kacheln lassen sich per **Drag & Drop** (sowie Pfeil-/Touch-Steuerung) frei anordnen oder einzeln ein-/ausblenden; beim Reduzieren der Spaltenanzahl werden Kacheln automatisch verlustfrei zusammengeführt. Gespeichert wird zentral auf dem NAS (`/etc/nas/dashboard_layout.json`), gültig für alle Geräte und Browser.
  * **Echte Dashboard-Widgets:** CPU RRD-Graph, CPU-Auslastungs-Donut, konzentrische Load-Average-Ringe (1m, 5m, 15m), Memory-Donut (inkl. ZFS ARC Live-Anzeige & Schnellzugriff auf das ARC-Tuning), aktive Dienst-Pills (SSH, SMB, ZFS), System-/Kernel-Info, Uptime, Netzwerk-Interface-Übersicht mit Live-Traffic-Graph, Update-Status und S.M.A.R.T.-Festplatten-Kacheln.
* **Nativer OpenZFS-Unterbau & Live-ARC-Tuning (First-Class Core Engine):**
  * **Kein optionales Plugin:** Anders als bei OpenMediaVault, wo ZFS lediglich über Third-Party-Plugins (omv-extras) nachgerüstet wird, ist OpenZFS in **Debian NAS** das fundamentale, native Kernspeichersystem.
  * **Umfassende ZFS-Verwaltung:** Pools, VDEV-Topologien, Datasets, Zvols, Point-in-Time Snapshots, periodische Snapshot-Tasks mit Retention-Pruning, Klone, Scrubbing, TRIM, **ZFS-Replication (`zfs send | zfs receive`)** (lokal auf einen Backup-Pool oder verschlüsselt via SSH mit integrierter Ed25519-Key-Generierung, inkrementell `-i`, rekursiv `-R`, komprimiert `-c` und raw `-w`) sowie zerstörungsgeschützte Danger-Modals direkt integriert.
  * **OpenZFS ARC Memory Tuning:** Live-Begrenzung von `zfs_arc_max` / `zfs_arc_min` im laufenden Betrieb inkl. Reboot-Persistenz in `/etc/modprobe.d/zfs.conf`.
* **Modernes Zero-JavaScript-Build Frontend (Go + HTMX + Alpine.js):**
  * **Kein Virtual-DOM- oder SPA-Ballast:** Saubere, modulare Go-Templates (`html/template`) statt monolithischem JavaScript.
  * **Flackerfreie Live-Telemetrie:** ZFS-Scrub-Fortschritt, Systemmetriken und Standby-Zustände werden live aktualisiert.
  * **Alpine.js:** Leichtgewichtige Client-Zustände für Tabs, Modals, Slide-Over-Drawer und Toasts.
  * **Tailwind CSS v4:** Integriert über die offizielle Standalone CLI (kein Node.js / kein npm nötig).
* **HDD-Standby funktioniert wirklich:**
  * System- und Statusabfragen wecken schlafende Festplatten **niemals** auf (`smartctl -n standby` und non-intrusives `hdparm -C`).
  * Alle ZFS-Datasets werden standardmäßig mit **`atime=off`** angelegt, sodass Lesezugriffe die Festplatten nicht permanent wachhalten.
  * Automatisches Spindown-Management via `hd-idle` und konfigurierbare Timer (Default 30 Minuten), gebunden an **eindeutige Hardware-IDs (`/dev/disk/by-id/` / Seriennummer)** – unabhängig von wechselnden `/dev/sdX`-Buchstaben nach einem Reboot.
  * 180s SCSI-Block-Timeout, `allow_restart=1` (für LSI SAS HBAs wie 9500-8i bei `Sense Key: Not Ready`) und `failmode=wait` verhindern ZFS-Pool-Suspends beim 15–20s Anlauf großer Enterprise-HDDs.
* **Notifications, Jobs & System Center (Glocken-Icon & „Notifications“-Menüpunkt):**
  * **Glocken-Dropdown:** Live-Tracking von ZFS Scrubs (inkl. Fortschrittsbalken), Cloud Sync Tasks, Snapshot-Tasks, S.M.A.R.T.-Tests, Warnungen und Ereignis-Log.
  * **E-Mail (SMTP) & Pushover Benachrichtigungen:** Konfigurierbar im neuen Sidebar-Menü **Notifications** (inkl. Test-Buttons, Zustellprotokoll und Anti-Spam-Cooldown).
  * **15 einzeln schaltbare Event-Trigger:** ZFS Pool Degraded/Faulted, ZFS Read/Write/Checksum-Errors, Pool-Kapazität ≥ 85 %, Scrub-Abschluss, S.M.A.R.T.-Fehler & defekte Sektoren, HDD-Überhitzung (≥ 50 °C), Cloud Sync Erfolg/Fehler, Snapshot-Task Erfolg/Fehler, fehlgeschlagene Web-UI-Logins, System-Überlastung, NAS-Neustart sowie verfügbare GitHub-Updates.
* **Integrierter GitHub-Updater (1x täglich & 1-Klick-Installation):**
  * **Täglicher Check:** Prüft alle 24 Stunden automatisch auf neue Commits im Repository (`MrCoopa/Debian-NAS`, Branch `main`).
  * **Dashboard, Topbar & System-Tab:** Live-Kachel **„Updates available“** auf dem Dashboard, Hinweis-Badge in der Topbar, Changelog (*What's New*), **„Check for Updates“**-Button und **1-Klick „Install Update & Restart“** (führt `git pull`, atomares Kompilieren und `systemctl restart nasd.service` inklusive automatischem UI-Reload aus).
* **Single-Binary-Architektur & Sicherheit (Go):**
  * Der gesamte Daemon inklusive Web-UI (HTML-Templates, CSS, Icons, HTMX, Alpine) wird in **eine einzige statische Binärdatei** kompiliert (`nasd`).
  * Startzeit: < 10 Millisekunden, RAM-Verbrauch: **nur ca. 15–25 MB RSS**.
  * **Echte System-Authentifizierung, HTTPS/TLS & Config-Backup:** Serverseitige 256-Bit-Sessions (`nas_session`, 3h TTL), Admin-Zugriffskontrolle, IP-basiertes Login-Rate-Limiting sowie Passwortprüfung gegen Linux `/etc/shadow` (yescrypt/SHA-512), Samba `pdbedit` und Web-UI-Benutzerhashes; optionaler **HTTPS / TLS Web-UI-Modus** (automatisches 10-Jahres ECDSA P-256 Self-Signed-Zertifikat oder eigenes PEM-Zertifikat, optionaler HTTP→HTTPS-Redirect) sowie **1-Klick Konfigurations-Backup & -Restore** (`/etc/nas/*.json`, Samba, NFS, Netzwerk, ZFS ARC & TLS als `.tar.gz`-Archiv).
  * **Services-Steuerung, Live-Logs & Netzwerk-Konfiguration:** Start/Stop/Restart für alle Kerndienste (`smbd`, `wsdd2`, `nfs-server`, `hd-idle`, `smartd`, `ssh`) inkl. Live-`journalctl`-Logviewer im Browser; vollständige Netzwerk-Verwaltung in der Web-UI (Statische IP, DHCP, Gateway, DNS, Jumbo Frames MTU 9000, LACP `802.3ad`-Bonding & 802.1Q VLANs in `/etc/network/interfaces.d/nas-ui.conf`).
  * **PostgreSQL `PGDATA`-Schutz:** Automatische Erkennung von `PG_VERSION`-Ordnern bewahrt zwingende `0700`-Berechtigungen bei Cloud-Restores und Share-Berechtigungsreparaturen.
* **Enterprise-Dateifreigaben (TrueNAS-Grade SMB / CIFS & NFS) & Benutzerverwaltung:**
  * **Globale SMB-Diensteinstellungen & Windows-Netzwerkerkennung:** Direkt in der Web-UI konfigurierbare **Windows-Workgroup** (`WORKGROUP` oder eigene Arbeitsgruppe), **NetBIOS-Servername**, **Explorer-Serverbeschreibung**, **WSDD / LLMNR Discovery (`wsdd2`)** für sofortige Sichtbarkeit im Windows 10/11 Datei-Explorer, NetBIOS Local Master Browser (`nmbd`), SMB-Mindestprotokoll (`SMB2`, `SMB3`, `NT1`), Paket-Signierung und globale SMB3-Verschlüsselung (`/etc/nas/smb_global.json`).
  * **Netzwerkdrucker & Multifunktions-Scanner (`Scan-to-SMB` Industriestandard):** Dediziertes **1-Klick Scanner-/MFP-Kompatibilitätsprofil** (optionale **NTLMv1-Authentifizierung** `ntlmv1-permitted` sowie `SMB1/NT1` für ältere Hardware-Kopierer) plus **Scanner-Share-Preset** (`oplocks = no`, `smb encrypt = off`, `force user` für direkte Dateieigentümerschaft und optionale IP-/Subnetz-Whitelist via `hosts allow`), kompatibel mit Brother, Kyocera, Canon, HP, Ricoh und Epson.
  * **TrueNAS-Style SMB Share-Presets, Vorgängerversionen, Home Shares & Active Sessions (`smbstatus`):** Vorlagen für *Default Team Share*, *Printer/Scanner*, *Private User Share (`0660/2770` + ABE)*, *Apple Time Machine (`vfs_fruit`)* und *Read-Only Archive*; **Windows-Vorgängerversionen / Shadow Copies (`vfs_shadow_copy2`)** direkt aus ZFS-Snapshots, **SMB3 Multichannel**, **User Home Shares (`[homes]`)** mit optionalem ZFS-Basispfad, **Papierkorb (`vfs_recycle` unter `.recycle/%U`) inkl. Auto-Purge (7–180 Tage)**, **SMB Audit Logging (`vfs_full_audit`)**, **Instant Host / Docker Inotify Sync** (`oplocks = no`, `strict sync = yes`, `aio = 0` + automatische `fs.inotify`-Kernel-Limits), **Custom Auxiliary Parameters** (global & pro Share), getrennte **Read/Write-** und **Read-Only-Benutzer**, **ABE** sowie Live-Ansicht **aktiver SMB-Verbindungen & offener Dateisperren (`smbstatus`)** inkl. Session-Trennung.
  * **NFS Kernel Server (TrueNAS-Grade):** Globale Server-Einstellungen direkt in der Web-UI (`/etc/nas/nfs_global.json` & `/etc/nfs.conf`: **NFSv3, NFSv4 / 4.1 / 4.2**, `nfsd`-Thread-Anzahl, `manage-gids` für >16 Gruppen, UDP-Support, Bind-IP). Pro Export konfigurierbare **Purpose-Presets** (*Proxmox VE*, *Kubernetes/Docker*, *High-Throughput Media*, *Read-Only*), **Maproot / Mapall Squash-Modi** (`no_root_squash`, `root_squash`, `all_squash` mit `anonuid`/`anongid`), **Sync vs. Async**, **Security (`sec=sys`, `krb5`, `krb5i`, `krb5p`)**, `crossmnt`, `insecure` sowie nicht-destruktives Aktivieren/Deaktivieren.
* **Cloud Sync Tasks nach TrueNAS-Vorbild (Bare-Metal Rclone Engine):**
  * 100% Linux-nativ & ohne Docker-Overhead.
  * Hetzner Storage Box (SFTP), S3, B2, WebDAV, Google Drive, OneDrive.
  * Zero-Knowledge Client-Side Encryption (`rclone crypt` mit Passphrase + Master Salt `password2`, voll kompatibel zu TrueNAS) & wählbare Filename Encryption (`standard`, `obfuscate`, `off`) inkl. **1-Klick „Restore from Cloud“**.
  * Freie Cronjob-Planung (`m h dom mon dow`) inkl. Presets, automatischer `SIGINT`-/`SIGKILL`-Stall-Überwachung (bei 0 B/s SFTP-Hängern), benutzerdefinierter Remote-Pfade, optionaler **ZFS-Snapshot-Konsistenz („Take ZFS Snapshot before Upload“)** inkl. Unter-Datasets (`/run/nas-cloudsync-snap`) für punktgenaue Uploads ohne laufende Schreibkonflikte sowie **klickbarem Datei-Transfer-Log pro Job**.

---

## Schnellstart auf Debian 13 (Trixie)

### 1. Minimales Debian 13 installieren
Installiere Debian 13 auf einer dedizierten Boot-SSD/NVMe.

### 2. Projekt nach `/opt/debian-nas` klonen & Installer ausführen
```bash
sudo git clone https://github.com/MrCoopa/Debian-NAS.git /opt/debian-nas
cd /opt/debian-nas
sudo ./debian/install.sh
```

### 3. Web-Interface aufrufen
Öffne im Browser:
```text
http://<ip-deines-nas>:8080
```

---

## Aktualisierung auf einem bestehenden Server

### Methode A: Direkt über die Web-UI (Empfohlen)
1. Öffne **System → Software Updates (GitHub)** (oder klicke auf die Dashboard-Kachel **„Updates available“**).
2. Klicke auf **„Check for Updates“** (zusätzlich prüft DebianNAS automatisch **1x täglich**).
3. Sobald ein Update gefunden wird, klicke auf **„Install Update & Restart“** — DebianNAS lädt die Änderungen von GitHub, baut `nasd` neu, startet den Service und lädt die Oberfläche automatisch neu.

### Methode B: Manuell per Terminal
```bash
cd /opt/debian-nas && git pull && cd backend && CGO_ENABLED=0 go build -ldflags="-s -w" -o /opt/debian-nas/bin/nasd.new ./cmd/nasd && sudo mv -f /opt/debian-nas/bin/nasd.new /opt/debian-nas/bin/nasd && sudo systemctl restart nasd.service
```
Alternativ über das vollständige Installations-Skript:
```bash
cd /opt/debian-nas
git pull
sudo ./debian/install.sh
```

---

## TrueNAS & OpenZFS Pool-Migration (Feature-Flags & Upgrade-Guide)

Wenn ein ZFS-Pool von TrueNAS SCALE (24.10+) importiert werden soll (`com.truenas:block_cloning_endian`):

### Weg A: Upgrade auf OpenZFS 2.4.4 via Sid-Pinning (Vollständige Schreib- & Leserechte)
```bash
echo "deb http://deb.debian.org/debian sid main contrib non-free-firmware" | sudo tee /etc/apt/sources.list.d/sid.list
sudo tee /etc/apt/preferences.d/sid << 'EOF'
Package: *
Pin: release a=sid
Pin-Priority: 100
EOF
sudo apt update
sudo apt install -y linux-headers-$(uname -r)
sudo apt install -t sid -y zfs-dkms zfsutils-linux
sudo rm -f /etc/apt/sources.list.d/sid.list /etc/apt/preferences.d/sid
sudo apt update
sudo reboot
```
Danach normal importieren: `zpool import DATA`

### Weg B: Schreibgeschützter Import & Daten-Migration
```bash
zpool import -f -o readonly=on DATA
zfs mount -a
rsync -avP /mnt/DATA/ /mnt/MEDIA-12TB/data/
zpool destroy DATA
```

---

## HDD-Standby & Power Management Guide

1. **Non-intrusive Statusabfragen:** Nur `smartctl -n standby -i <disk>` und `hdparm -C <disk>`.
2. **S.M.A.R.T.-Daemon Schutz (`smartd`):** Automatisch konfiguriert mit `-n standby`.
3. **ZFS `atime=off`:** Verhindert Metadaten-Schreibzugriffe bei reinem Lesen.
4. **Spindown-Timer via `hd-idle`:** 30 Minuten Standard-Timer (`1800s`), granular konfigurierbar.
5. **Schutz vor ZFS "SUSPENDED" beim Aufwachen (LSI HBA `allow_restart=1` & 180s Timeout):**
   * 180s SCSI-Block-Timeout & `ATTR{device/allow_restart}="1"` (`/etc/udev/rules.d/99-hdd-timeout.rules`): Zwingt den Linux-SCSI-Treiber bei `Sense Key: Not Ready` (während die Spindel am SAS-Controller anläuft), automatisch einen Motor-Startbefehl zu senden und geduldig zu warten, statt einen I/O-Error an ZFS zu melden.
   * SATA ALPM auf `max_performance`.
   * ZFS Pool `failmode=wait`.
6. **Globale APM- & EPC-Deaktivierung:**
   * Deaktiviert per `@reboot`-Root-Cronjob interne WD/Seagate Firmware-Timer (`STANDBY=0`, `apm,off`).

---

## Cloud Sync & Hetzner Storage Box Guide

* **AES-256 Rclone Crypt:** Client-seitige Zero-Knowledge-Verschlüsselung im RAM vor der Übertragung.
* **Filename Encryption:** `Off (Plain Names)` für lesbare Verzeichnisstrukturen bei 100% verschlüsseltem Inhalt, oder `Standard` für vollständige EME-Verschleierung.
* **Dataset-Mapping:** Automatische 1:1 Spiegelung der ZFS-Pfade nach `/backup/<Pool>/<Dataset>`.
* **Disaster Recovery:** Wiederherstellung direkt über WebUI (PULL Task) oder pure Rclone CLI auf jedem beliebigen Rechner.

---

<br/>
<br/>

---

<div id="-english"></div>

# 🇬🇧 English

An uncompromisingly fast, lightweight NAS operating system frontend and daemon built on **Debian 13 (Trixie)**, native **OpenZFS** storage architecture, **Samba**, **NFS**, and **Rclone** — engineered for peak performance, intuitive configuration, and **real, working HDD spindown/standby**.

[⬅️ Zur deutschen Dokumentation wechseln](#-deutsch) | [📄 Open standalone README.en.md](README.en.md)

---

## Highlights (EN)

* **OpenMediaVault 6 / 7 Dark Dashboard Design (Customizable via Drag & Drop):**
  * **Authentic OMV Design System:** Distinctive blue topbar (`#008be5`), dark charcoal sidebar (`#181818`), breadcrumb navigation (`🏠 | Dashboard`), and responsive dashboard layouts.
  * **Customizable 1–4 Columns & Thematic Sections:** Instantly switch between **1, 2, 3, or 4 columns side-by-side (`1x–4x`)** as well as between the **Column Grid** and **Thematic Sections** (custom section titles, 6 accent colors, **1–4 columns** per group). Rearrange any of the 11 tiles via **Drag & Drop** (or arrow/touch controls) and show/hide individual widgets; persisted centrally on the NAS (`/etc/nas/dashboard_layout.json`) across all devices and browsers.
  * **Real Dashboard Widgets:** CPU RRD graph, CPU utilization donut, concentric load average rings (1m, 5m, 15m), memory donut (with ZFS ARC auto-detection & quick tune button), active service pills (SSH, SMB, ZFS), OS/kernel info, uptime, network interface overview with live throughput chart, update status, and S.M.A.R.T. physical disk tiles.
* **Native OpenZFS Foundation & Live ARC Tuning (First-Class Core Engine):**
  * **No Optional Plugin:** Unlike OpenMediaVault, where ZFS is only retrofitted through third-party plugins (omv-extras), OpenZFS in **Debian NAS** is the fundamental, native core storage system.
  * **Comprehensive ZFS Management & Replication:** Pools, VDEV topologies, datasets, zvols, point-in-time snapshots, periodic snapshot tasks with retention pruning, **ZFS Replication (`zfs send | zfs receive`)** (local pool or remote SSH with built-in Ed25519 key generator, incremental `-i`, recursive `-R`, `-c` compressed, `-w` raw streams), clones, scrubbing, TRIM, and destructive action confirmation modals built in.
  * **OpenZFS ARC Memory Tuning:** Configure live `zfs_arc_max` / `zfs_arc_min` limits at runtime with automatic persistence in `/etc/modprobe.d/zfs.conf`.
* **Modern Zero-JavaScript-Build Frontend (Go + HTMX + Alpine.js):**
  * **No Virtual DOM or SPA Overhead:** Clean, modular Go templates (`html/template`) instead of monolithic JavaScript frameworks.
  * **Flicker-Free Live Telemetry:** ZFS scrub progress, system metrics, and disk standby states update seamlessly without jumping or loss of UI focus.
  * **Alpine.js:** Lightweight client state management for tabs, modals, slide-over drawers, dropdowns, and toast notifications.
  * **Tailwind CSS v4:** Integrated via the official standalone CLI (no Node.js or npm required).
* **Real, Working HDD Standby (Power Saving that actually works):**
  * System and status telemetry queries **never** spin up sleeping drives (using non-intrusive `smartctl -n standby` and `hdparm -C`).
  * All ZFS datasets are created with **`atime=off`** by default so read operations do not permanently keep hard drives awake.
  * Automatic spindown management via `hd-idle` with configurable per-disk timers (5m to 2h, or Always On; default 30m).
  * Global firmware APM & EPC disabling on boot to prevent disks from waking themselves up every 30 minutes.
  * 180-second SCSI device timeout, `allow_restart=1` (`udev` fix for LSI SAS HBAs returning `Sense Key: Not Ready` during spin-up), and `failmode=wait` to safely bridge 15–20s spin-up delays of large helium enterprise drives without ZFS I/O freezes.
* **Notifications, Jobs & System Center (Topbar Bell & Dedicated „Notifications“ Tab):**
  * **Live Status Indicator:** Real-time badge dot (pulsing blue when jobs are active, red for critical alerts, amber for warnings, green for all healthy).
  * **Email (SMTP) & Pushover Channels:** Configure SMTP (STARTTLS/SSL) and Pushover alerts directly in the **Notifications** sidebar tab with live test buttons, anti-spam cooldowns, and a 30-entry delivery log.
  * **15 Granular Event Triggers:** Toggle alerts for ZFS Pool Degraded/Faulted, VDEV I/O errors, Pool capacity ≥ 85 %, ZFS Scrub completion, S.M.A.R.T. failures & bad sectors, disk overheating (≥ 50 °C), Cloud Sync success/failure, Snapshot task success/failure, failed Web-UI logins, system thermal/RAM overload, daemon startup/reboot, and available GitHub updates.
  * **Running & Completed Jobs:** Live tracking of ZFS Scrubs, Rclone Cloud Sync tasks, Periodic Snapshot tasks, and S.M.A.R.T. self-tests.
* **Built-in GitHub Self-Updater (Daily Check & 1-Click Install):**
  * **Automatic Daily Check:** Checks `MrCoopa/Debian-NAS` (`main`) every 24 hours for new commits.
  * **Dashboard Tile, Topbar Badge & System Tab:** Live status on the **Updates available** dashboard tile, a topbar update badge, commit changelog (*What's New*), manual **Check for Updates** button, and **1-Click Install Update & Restart** (atomic `git pull` + `go build` + `systemctl restart nasd.service` with automatic UI reload).
* **Single-Binary Architecture & Security (Go):**
  * The entire daemon including the WebUI (HTML templates, CSS, icons, HTMX, Alpine) compiles into **a single static binary** (`nasd`).
  * Startup time: < 10 milliseconds; idle RAM usage: **only ~15–25 MB RSS**.
  * **System Auth, HTTPS/TLS, Service Control, Network UI & Config Backup:** Server-side 256-bit sessions (`nas_session`, 3h TTL), IP rate limiting, `/etc/shadow` + Samba `pdbedit` auth; optional **HTTPS / TLS mode** (auto ECDSA P-256 self-signed or custom PEM cert + HTTP→HTTPS redirect); **1-Click Config Backup & Restore** (`.tar.gz`); **Services Start/Stop/Restart + `journalctl` Live Logs**; **Network UI** for Static IP, DHCP, MTU 9000, LACP `802.3ad` Bonding, and VLANs (`/etc/network/interfaces.d/nas-ui.conf`).
  * **PostgreSQL `PGDATA` Preservation:** Automatically detects `PG_VERSION` directories during Cloud Restores and permission repairs to preserve strict `0700` permissions and ownership.
* **Enterprise File Shares (TrueNAS-Grade SMB / CIFS & NFS) & User Management:**
  * **Global SMB Service & Windows Explorer Discovery:** Configure **Windows Workgroup**, **NetBIOS Server Name**, **Server Description**, **Windows 10/11 Network Discovery (`wsdd2` WSD + LLMNR)**, **NetBIOS Local Master Browser (`nmbd`)**, **Minimum SMB Protocol (`SMB2`, `SMB3`, `NT1`)**, **SMB Packet Signing**, and **Global SMB3 Encryption** directly in the WebUI (`/etc/nas/smb_global.json`).
  * **Network Printer & Scanner Support (`Scan-to-SMB` Industry Standard):** Built-in **1-Click Scanner/MFP Compatibility** (`ntlm auth = ntlmv1-permitted` and optional `NT1` for legacy office copiers) paired with a dedicated **Scanner Share Preset** (`oplocks = no`, `smb encrypt = off`, `force user` ownership mapping, and `hosts allow` IP/CIDR whitelisting) for reliable multi-page PDF/TIFF scanning from Brother, Kyocera, Canon, HP, Ricoh, and Epson devices.
  * **Granular Permissions, Shadow Copies, Home Shares, Active SMB Sessions (`smbstatus`) & VFS Features:** TrueNAS-style purpose presets (*Default*, *Scanner*, *Private `0660/2770` + ABE*, *Time Machine*, *Read-Only*), **Windows Previous Versions / Shadow Copies (`vfs_shadow_copy2`)** backed by ZFS snapshots, **SMB3 Multichannel**, **User Home Shares (`[homes]`)** with optional ZFS base path, **Recycle Bin (`vfs_recycle`) with configurable Auto-Purge retention**, **SMB Audit Logging (`vfs_full_audit`)**, **Instant Host / Docker Inotify Sync** (`oplocks = no`, `strict sync = yes`, `aio = 0` + automatic `fs.inotify` kernel limits), validated **Custom Auxiliary Parameters** (global & per-share), separate **Read/Write** and **Read-Only** user assignments, **ABE**, and live **Active SMB Sessions (`smbstatus`)** table with 1-click disconnect.
  * **NFS Kernel Server (TrueNAS-Grade):** Global service settings directly in the WebUI (`/etc/nas/nfs_global.json` & `/etc/nfs.conf`: **NFSv3, NFSv4 / 4.1 / 4.2**, `nfsd` thread count, `manage-gids` for >16 Unix groups, optional UDP, Bind IP). Per-export **Purpose Presets** (*Proxmox VE*, *Kubernetes/Docker*, *High-Throughput Media*, *Read-Only*), **Maproot / Mapall squash modes** (`no_root_squash`, `root_squash`, `all_squash` with `anonuid`/`anongid`), **Sync vs. Async**, **Security flavors (`sec=sys`, `krb5`, `krb5i`, `krb5p`)**, `crossmnt`, `insecure`, and non-destructive enable/disable toggles.
* **TrueNAS-Style Cloud Sync Tasks (Bare-Metal Rclone Engine):**
  * **100% Linux Native & Container-Free:** Maximum throughput and minimal latency through direct OS process execution on Debian 13.
  * **Multi-Cloud & SFTP Support:** Ready-to-use profiles for **Hetzner Storage Box (SFTP)**, Nextcloud/ownCloud (WebDAV), Backblaze B2, Amazon S3 / S3-compatible object storage (MinIO, Wasabi, Cloudflare R2), Google Drive, and Microsoft OneDrive.
  * **Standard TrueNAS Transfer Modes:** `COPY`, `SYNC`, and `MOVE` plus **1-Click Restore from Cloud**.
  * **Zero-Knowledge Client-Side Encryption:** `rclone crypt` in memory with independent passphrases and master salts (`password2`, fully TrueNAS-compatible).
  * **TrueNAS-Style ZFS Snapshot Consistency & Transfer Log:** Optional **Take ZFS Snapshot before Upload (`use_snapshot`)** for PUSH jobs creates a temporary recursive read-only ZFS snapshot (staging parent + child datasets cleanly under `/run/nas-cloudsync-snap`) and destroys it after completion; plus a **clickable per-job Transfer Log** (`GET /api/v1/cloudsync/jobs/details`).
  * **Granular Filename Encryption:** `Off (Plain Names)` for readable folders with 100% encrypted contents, or `Standard` for full AES-256-EME obfuscation.
* **Hardware-Agnostic Storage Management:**
  * Disks identified via persistent paths (`/dev/disk/by-id/`).
  * 45Drives Houston chassis & drive-bay identification, S.M.A.R.T. testing, and locate LED support.

---

## Quickstart on Debian 13 (Trixie)

### 1. Install Minimal Debian 13
Install Debian 13 (e.g. via minimal Netinst ISO) on a dedicated boot SSD/NVMe.

### 2. Clone Repository to `/opt/debian-nas` & Run Installer
```bash
sudo git clone https://github.com/MrCoopa/Debian-NAS.git /opt/debian-nas
cd /opt/debian-nas
sudo ./debian/install.sh
```

### 3. Open Web Interface
Open your web browser and navigate to:
```text
http://<nas-ip-address>:8080
```

---

## Updating an Existing Server

### Option A: 1-Click Update in WebUI (Recommended)
1. Open **System → Software Updates (GitHub)** (or click the **Updates available** tile on the Dashboard).
2. Click **Check for Updates** (DebianNAS also checks GitHub automatically **once every 24 hours**).
3. When an update is available, click **Install Update & Restart** to pull, rebuild `nasd`, restart `nasd.service`, and reload the WebUI automatically.

### Option B: Manual CLI Update
```bash
cd /opt/debian-nas && git pull && cd backend && CGO_ENABLED=0 go build -ldflags="-s -w" -o /opt/debian-nas/bin/nasd.new ./cmd/nasd && sudo mv -f /opt/debian-nas/bin/nasd.new /opt/debian-nas/bin/nasd && sudo systemctl restart nasd.service
```
Or re-run the full installer:
```bash
cd /opt/debian-nas
git pull
sudo ./debian/install.sh
```

---

## TrueNAS & OpenZFS Pool Migration (Feature Flags & Upgrade Guide)

When importing a ZFS pool from an external system with newer feature flags (such as `com.truenas:block_cloning_endian` from TrueNAS SCALE 24.10+):

### Option A: Upgrade to OpenZFS 2.4.4 via Sid Pinning (Full Read & Write Access)
```bash
echo "deb http://deb.debian.org/debian sid main contrib non-free-firmware" | sudo tee /etc/apt/sources.list.d/sid.list
sudo tee /etc/apt/preferences.d/sid << 'EOF'
Package: *
Pin: release a=sid
Pin-Priority: 100
EOF
sudo apt update
sudo apt install -y linux-headers-$(uname -r)
sudo apt install -t sid -y zfs-dkms zfsutils-linux
sudo rm -f /etc/apt/sources.list.d/sid.list /etc/apt/preferences.d/sid
sudo apt update
sudo reboot
```
Then import normally: `zpool import DATA`

### Option B: Read-Only Import & Data Migration (Standard Debian)
```bash
zpool import -f -o readonly=on DATA
zfs mount -a
rsync -avP /mnt/DATA/ /mnt/MEDIA-12TB/data/
zpool destroy DATA
```

---

## HDD Standby & Power Management Guide

1. **Non-Intrusive Status Telemetry:** Uses `smartctl -n standby -i <disk>` and `hdparm -C <disk>`. Never wakes sleeping drive spindles.
2. **S.M.A.R.T. Daemon Protection (`smartd`):** Configured with `-n standby` to prevent periodic spin-ups.
3. **ZFS `atime=off`:** Default on all datasets to avoid metadata writes on read operations.
4. **Spindown Timers via `hd-idle`:** Configured to 30 minutes (`1800s`) by default, with per-disk configuration via WebUI.
5. **Protection Against ZFS "SUSPENDED" on Wake-Up (LSI HBA `allow_restart=1` & 180s Timeout):**
   * 180s SCSI device timeout & `ATTR{device/allow_restart}="1"` (`/etc/udev/rules.d/99-hdd-timeout.rules`) instructs the Linux SCSI disk driver to intercept `Sense Key: Not Ready` from SAS HBAs (like LSI 9500-8i), send a motor start command, and wait for full RPM without reporting premature I/O errors to ZFS.
   * SATA ALPM set to `max_performance` prevents link dropouts.
   * Pool `failmode=wait` prevents kernel dropouts during spin-up delays.
6. **Global APM & EPC Disabling:**
   * Automatically disables conflicting internal firmware timers (`STANDBY=0`, `apm,off`) via `@reboot` root cronjob.

---

## Cloud Sync & Hetzner Storage Box Guide

* **TrueNAS-Style Architecture:** Direct Rclone engine integration without Docker overhead.
* **Zero-Knowledge Encryption:** AES-256 Rclone Crypt encrypted in memory before network transmission.
* **Filename Encryption:** Choose between `Off (Plain Names)` for easy directory browsing with encrypted file contents, or `Standard` for full obscurity.
* **Automated Hierarchy:** Auto-maps source datasets to `/backup/<Pool>/<Dataset>`.
* **Disaster Recovery:** Restore via WebUI PULL task or standalone Rclone CLI on any machine.

---

## Running Backend Unit Tests

```bash
cd backend
go test -v ./...
```
