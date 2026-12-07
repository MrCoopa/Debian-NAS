# Debian NAS (Debian 13 "Trixie" + Go + HTMX)

[🇩🇪 Zur deutschen Version wechseln](README.md)

An uncompromisingly fast, lightweight NAS operating system frontend and daemon built on **Debian 13 (Trixie)**, native **OpenZFS** storage architecture, **Samba**, **NFS**, and **Rclone** — engineered for peak performance, intuitive configuration, and **real, working HDD spindown/standby**.

---

## Highlights

* **OpenMediaVault 6 / 7 Dark Dashboard Design (Customizable via Drag & Drop):**
  * **Authentic OMV Design System:** Distinctive blue topbar (`#008be5`), dark charcoal sidebar (`#181818`), breadcrumb navigation (`🏠 | Dashboard`), and responsive dashboard layouts.
  * **Customizable 1–4 Columns & Thematic Sections:** Instantly switch between **1, 2, 3, or 4 columns side-by-side (`1x–4x`)** as well as between the **Column Grid** and **Thematic Sections** (custom section titles, 6 accent colors, **1–4 columns** per group). Rearrange any of the 11 tiles via **Drag & Drop** (or arrow/touch controls) and show/hide individual widgets; persisted centrally on the NAS (`/etc/nas/dashboard_layout.json`) across all devices and browsers.
  * **Real Dashboard Widgets:** CPU RRD graph, CPU utilization donut, concentric load average rings (1m, 5m, 15m), memory donut (with ZFS ARC auto-detection & quick tune button), active service pills (SSH, SMB, ZFS), OS/kernel info, uptime, network interface overview with live throughput chart, update status, and S.M.A.R.T. physical disk tiles.
* **Native OpenZFS Foundation & Live ARC Tuning (First-Class Core Engine):**
  * **No Optional Plugin:** Unlike OpenMediaVault, where ZFS is only retrofitted through third-party plugins (omv-extras), OpenZFS in **Debian NAS** is the fundamental, native core storage system.
  * **Comprehensive ZFS Management & Replication:** Pools, VDEV topologies, datasets, zvols, point-in-time snapshots, periodic snapshot tasks with retention pruning, **ZFS Replication (`zfs send | zfs receive`)** (local backup pool or remote ZFS server via SSH with built-in Ed25519 key generator, incremental `-i`, recursive `-R`, `-c` compressed, `-w` raw streams), clones, scrubbing, TRIM, and destructive action confirmation modals built in.
  * **OpenZFS ARC Memory Tuning:** Configure live `zfs_arc_max` / `zfs_arc_min` limits at runtime with automatic persistence in `/etc/modprobe.d/zfs.conf`.
* **Modern Zero-JavaScript-Build Frontend (Go + HTMX + Alpine.js):**
  * **No Virtual DOM or SPA Overhead:** Clean, modular Go templates (`html/template`) instead of monolithic JavaScript frameworks.
  * **Flicker-Free Live Telemetry:** ZFS scrub progress, system metrics, and disk standby states update seamlessly without jumping or loss of UI focus.
  * **Alpine.js:** Lightweight client state management for tabs, modals, slide-over drawers, dropdowns, and toast notifications.
  * **Tailwind CSS v4:** Integrated via the official standalone CLI (no Node.js or npm required).
* **Real, Working HDD Standby (Power Saving that actually works):**
  * System and status telemetry queries **never** spin up sleeping drives (using non-intrusive `smartctl -n standby` and `hdparm -C`).
  * All ZFS datasets are created with **`atime=off`** by default so read operations do not permanently keep hard drives awake.
  * Automatic spindown management via `hd-idle` with configurable per-disk timers (5m to 2h, or Always On).
  * Global firmware APM & EPC disabling on boot to prevent disks from waking themselves up every 30 minutes.
  * 180-second SCSI device timeout, `allow_restart=1` (`udev`), and `failmode=wait` to safely bridge 15–20s spin-up delays of large helium enterprise drives without ZFS I/O freezes.
* **Built-in GitHub Self-Updater (Daily Check & 1-Click Install):**
  * **Automatic Daily Check:** Checks `MrCoopa/Debian-NAS` (`main`) every 24 hours for new commits.
  * **Dashboard Tile, Topbar Badge & System Tab:** Live status on the **Updates available** dashboard tile, a topbar update pill, commit changelog (*What's New*), manual **Check for Updates** button, and **1-Click Install Update & Restart** (atomic `git pull` + `go build` + `systemctl restart nasd.service` + automatic browser reload).
* **Single-Binary Architecture & Security (Go):**
  * The entire daemon including the WebUI (HTML templates, CSS, icons, HTMX, Alpine) compiles into **a single static binary** (`nasd`).
  * Startup time: < 10 milliseconds.
  * Idle RAM usage: **only ~15–25 MB RSS**.
  * **System Auth, HTTPS/TLS, Service Control, Network UI & Config Backup:** Server-side 256-bit sessions (`nas_session`, 3h TTL), IP rate limiting, `/etc/shadow` + Samba `pdbedit` auth; optional **HTTPS / TLS mode** (auto ECDSA P-256 self-signed or custom PEM cert + HTTP→HTTPS redirect); **1-Click Config Backup & Restore** (`.tar.gz`); **Services Start/Stop/Restart + `journalctl` Live Logs**; **Network UI** for Static IP, DHCP, MTU 9000, LACP `802.3ad` Bonding, and VLANs (`/etc/network/interfaces.d/nas-ui.conf`).
* **Notifications, Jobs & System Center (Topbar Bell & Dedicated „Notifications“ Tab):**
  * **Live Status Indicator:** Real-time badge dot (pulsing blue when jobs are active, red for critical alerts, amber for warnings, green for all healthy).
  * **Email (SMTP) & Pushover Channels:** Configure SMTP (STARTTLS/SSL) and Pushover alerts directly in the **Notifications** sidebar tab with live test buttons, anti-spam cooldowns, and a 30-entry delivery log.
  * **15 Granular Event Triggers:** Toggle alerts for ZFS Pool health/errors/capacity/scrubs, S.M.A.R.T. failures & overheating, Cloud Sync success/failure, Snapshot task success/failure, failed Web-UI logins, system thermal/RAM overload, daemon startup, and GitHub updates.
  * **Running & Completed Jobs:** Live tracking of ZFS Scrubs (with percentage progress bars), Rclone Cloud Sync tasks, Periodic Snapshot tasks, and S.M.A.R.T. self-tests.
  * **Event Log:** Chronological activity stream with a 1-click "Clear Log" action.
* **Enterprise File Shares (TrueNAS-Grade SMB / CIFS & NFS) & User Management:**
  * **Global SMB Service & Windows Explorer Discovery:** Configure **Windows Workgroup**, **NetBIOS Server Name**, **Server Description**, **Windows 10/11 Network Discovery (`wsdd2` WSD + LLMNR)**, **NetBIOS Local Master Browser (`nmbd`)**, **Minimum SMB Protocol (`SMB2`, `SMB3`, `NT1`)**, **SMB Packet Signing**, and **Global SMB3 Encryption** directly in the WebUI (`/etc/nas/smb_global.json`).
  * **Network Printer & Scanner Support (`Scan-to-SMB` Industry Standard):** Built-in **1-Click Scanner/MFP Compatibility** (`ntlm auth = ntlmv1-permitted` and optional `NT1` for legacy office copiers) paired with a dedicated **Scanner Share Preset** (`oplocks = no`, `smb encrypt = off`, `force user` ownership mapping, and `hosts allow` IP/CIDR whitelisting) for reliable multi-page PDF/TIFF scanning from Brother, Kyocera, Canon, HP, Ricoh, and Epson devices.
  * **Granular Permissions, Shadow Copies, Home Shares, Active SMB Sessions (`smbstatus`) & VFS Features:** TrueNAS-style purpose presets (*Default*, *Scanner*, *Private `0660/2770` + ABE*, *Time Machine*, *Read-Only*), **Windows Previous Versions / Shadow Copies (`vfs_shadow_copy2`)** backed by ZFS snapshots, **SMB3 Multichannel**, **User Home Shares (`[homes]`)** with optional ZFS base path, **Recycle Bin (`vfs_recycle`) with configurable Auto-Purge retention**, **SMB Audit Logging (`vfs_full_audit`)**, **Instant Host / Docker Inotify Sync** (`oplocks = no`, `strict sync = yes`, `aio = 0` + automatic `fs.inotify` kernel limits), validated **Custom Auxiliary Parameters** (global & per-share), separate **Read/Write** and **Read-Only** user assignments, **ABE**, and live **Active SMB Sessions (`smbstatus`)** table with 1-click disconnect.
  * **NFS Kernel Server (TrueNAS-Grade):** Global service settings directly in the WebUI (`/etc/nas/nfs_global.json` & `/etc/nfs.conf`: **NFSv3, NFSv4 / 4.1 / 4.2**, `nfsd` thread count, `manage-gids` for >16 Unix groups, optional UDP, Bind IP). Per-export **Purpose Presets** (*Proxmox VE*, *Kubernetes/Docker*, *High-Throughput Media*, *Read-Only*), **Maproot / Mapall squash modes** (`no_root_squash`, `root_squash`, `all_squash` with `anonuid`/`anongid`), **Sync vs. Async**, **Security flavors (`sec=sys`, `krb5`, `krb5i`, `krb5p`)**, `crossmnt`, `insecure`, and non-destructive enable/disable toggles.
* **TrueNAS-Style Cloud Sync Tasks (Bare-Metal Rclone Engine):**
  * **100% Linux Native & Container-Free:** Maximum throughput and minimal latency through direct OS process execution on Debian 13.
  * **Multi-Cloud & SFTP Support:** Ready-to-use profiles for **Hetzner Storage Box (SFTP)**, Nextcloud/ownCloud (WebDAV), Backblaze B2, Amazon S3 / S3-compatible object storage (MinIO, Wasabi, Cloudflare R2), Google Drive, and Microsoft OneDrive.
  * **Standard TrueNAS Transfer Modes:**
    * `COPY`: Safely copies new and changed files; remote files are never deleted (Safe Mode).
    * `SYNC`: Exact 1:1 mirror; files deleted locally are pruned from remote storage.
    * `MOVE`: Moves files after successful upload to free up local disk space.
  * **Zero-Knowledge Client-Side Encryption (AES-256 Rclone Crypt):**
    * In-memory encryption/decryption before network transfer via dynamic crypt overlays (`cs_crypt_<id>`). The cloud provider stores only unreadable cipher blocks.
    * Full separation of Encryption Passphrase and cryptographic Master Salt.
  * **Granular Filename Encryption:**
    * `Off (Plain Names)`: Folder and file names remain human-readable on Hetzner/Cloud for easy navigation, while all file contents are strictly AES-256 encrypted.
    * `Standard`: Obfuscates both file contents and directory hierarchies using AES-256-EME.
    * `Obfuscate`: File name obfuscation for storage targets with length or character limitations.
  * **Automatic Dataset Hierarchy Mapping (`/backup/<Pool>/<Dataset>`):**
    * Automatic path expansion and 1-click normalization (`🔄 Dataset Path`) to mirror ZFS hierarchies cleanly on remote storage.
  * **Empty Directory Replication (`--create-empty-src-dirs`):**
    * Replicates newly created, empty folders and datasets reliably.
  * **Instant Task Abort & Dry-Run Mode:**
    * Cancel running uploads instantly via OS signals (`SIGTERM`/`SIGKILL`), and test transfers safely using `--dry-run`.
* **Hardware-Agnostic Storage Management:**
  * Disks identified via persistent paths (`/dev/disk/by-id/`).
  * 45Drives Houston chassis & drive-bay identification, S.M.A.R.T. testing, and locate LED support.

---

## Project Structure

```text
Debian-Nas/
├── backend/
│   ├── cmd/nasd/main.go            # Daemon entry point
│   ├── internal/
│   │   ├── api/                    # REST API & HTMX UI Handlers
│   │   │   ├── api.go
│   │   │   ├── ui_handlers.go
│   │   │   ├── dashboard_layout.go # Customizable dashboard layout store & endpoints
│   │   │   └── notifications_test.go
│   │   ├── web/                    # Go Template Engine & Web Assets
│   │   │   ├── web.go              # //go:embed templates/* & static/*
│   │   │   ├── templates/          # Modular HTML templates
│   │   │   │   ├── layout.html     # Master cockpit layout & Alpine state
│   │   │   │   ├── partials/       # Topbar, notifications, updates, metrics, pools, disks, etc.
│   │   │   │   └── modals/         # Modal dialogs (Shares, Pools, Disks, Snaps, CloudSync)
│   │   │   └── static/             # Embedded assets (HTMX, Alpine, CSS)
│   │   │       ├── htmx.min.js
│   │   │       ├── alpine.min.js
│   │   │       ├── tailwind.css    # Compiled Tailwind CSS
│   │   │       ├── style.css       # PatternFly Enterprise theme
│   │   │       └── input.css       # Tailwind source CSS
│   │   ├── zfs/                    # OpenZFS pools, datasets, snapshot tasks, scrubs & failmode
│   │   ├── disks/                  # HDD detection, standby check, SMART, spindown
│   │   ├── shares/                 # Samba (smb.conf), NFS (/etc/exports), auth & user management
│   │   ├── cloudsync/              # Rclone integration (B2, Drive, S3, SFTP)
│   │   ├── notify/                 # Email (SMTP) & Pushover notification engine + cooldowns
│   │   ├── cronutil/               # 5-field cron validation, matching & NextRun calculation
│   │   ├── validate/               # Input & path sanitization
│   │   ├── config/                 # Configuration manager
│   │   └── system/                 # Linux kernel telemetry, ARC tuning, networking & GitHub updater
│   ├── static/                     # Synchronous asset mirror
│   ├── go.mod
│   └── go.sum
├── debian/
│   ├── install.sh                  # 1-Click installer for Debian 13 (/opt/debian-nas)
│   └── nasd.service                # Systemd service unit
├── scripts/
│   ├── build-css.sh                # Tailwind standalone CLI builder (Linux)
│   └── build-css.ps1               # Tailwind standalone CLI builder (Windows)
├── Makefile                        # Build, CSS, and deployment targets
├── README.md                       # German documentation (with English switcher)
└── README.en.md                    # English documentation
```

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

The script will automatically:
1. Enable `contrib` and `non-free-firmware` in package repositories.
2. Install `zfsutils-linux`, `samba`, `wsdd2` (or `wsdd`), `nfs-kernel-server`, `hd-idle`, `smartmontools`, `fio`, and `rclone`.
3. Set up global HDD wake-up protection (`99-hdd-timeout.rules` with 60s timeout, `@reboot` APM/EPC disabling).
4. Compile the static Go binary to `/opt/debian-nas/bin/nasd` (symlinked to `/usr/local/bin/nasd`).
5. Configure Samba with `/etc/samba/nas-shares.conf` and Windows network discovery.
6. Install and enable the `nasd.service` systemd unit and start it immediately.

### 3. Open Web Interface
Open your web browser and navigate to:
```text
http://<nas-ip-address>:8080
```

---

## Updating an Existing Server

### Option A: 1-Click Update in WebUI (Recommended)
1. Open **System → Software Updates (GitHub)** (or click the **Updates available** tile on the Dashboard / topbar update badge).
2. Click **Check for Updates** (DebianNAS also checks GitHub automatically **once every 24 hours**).
3. When an update is available, inspect the commit changelog and click **Install Update & Restart** to pull, rebuild `nasd`, restart `nasd.service`, and reload the WebUI automatically.

### Option B: Manual CLI Update
To update your running installation manually via terminal:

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

When importing a ZFS pool from an external system (such as **TrueNAS SCALE 24.10 "Electric Eel" or newer**), you may encounter this message:

```text
cannot import 'DATA': unsupported version or feature
This pool uses the following feature(s) not supported by this system:
com.truenas:block_cloning_endian (Fixes BRT ZAP endianness on new pools.)
All unsupported features are only required for writing to the pool.
The pool can be imported using '-o readonly=on'.
```

### Background
TrueNAS SCALE 24.10 uses OpenZFS 2.4+, which activates the `com.truenas:block_cloning_endian` feature flag. Debian 13 (Trixie) ships with OpenZFS 2.3.9 by default. Because ZFS feature flags are a one-way street, OpenZFS 2.3 blocks read-write imports to protect data integrity.

### Option A: Upgrade to OpenZFS 2.4.4 (Full Read & Write Access)
Debian **Sid (Unstable)** already packages OpenZFS **2.4.4**. Using **APT pinning**, we ensure that **only OpenZFS** is pulled from Sid while the rest of the OS remains 100% stable on Debian 13 (Trixie):

```bash
# 1. Add Sid repository
echo "deb http://deb.debian.org/debian sid main contrib non-free-firmware" | sudo tee /etc/apt/sources.list.d/sid.list

# 2. Configure APT pinning (Priority 100 = Sid packages are never installed automatically)
sudo tee /etc/apt/preferences.d/sid << 'EOF'
Package: *
Pin: release a=sid
Pin-Priority: 100
EOF

# 3. Update package index
sudo apt update

# 4. Install matching kernel headers for your running Trixie kernel
sudo apt install -y linux-headers-$(uname -r)

# 5. Selectively install OpenZFS 2.4 from Sid (builds kernel module for your 6.12 kernel)
sudo apt install -t sid -y zfs-dkms zfsutils-linux

# 6. Remove Sid sources (system stays 100% clean Trixie)
sudo rm -f /etc/apt/sources.list.d/sid.list /etc/apt/preferences.d/sid
sudo apt update

# 7. Reboot to load the newly compiled kernel module
sudo reboot
```

After rebooting, your NAS supports all TrueNAS 24.10+ features and the pool can be imported normally:
```bash
zpool import DATA
```

### Option B: Read-Only Import & Data Migration (Recommended for Standard Debian)
If you prefer not to mix packages from Sid:
1. **Import in Read-Only Mode:**
   - In the WebUI: Tick the **"Read-Only Import (-o readonly=on)"** option in the pool import dialog.
   - Via CLI:
     ```bash
     zpool import -f -o readonly=on DATA
     zfs mount -a
     ```
2. **Transfer data to your main pool:**
   ```bash
   rsync -avP /mnt/DATA/ /mnt/MEDIA-12TB/data/
   ```
3. **Destroy the old pool and recreate natively:**
   ```bash
   zpool destroy DATA
   ```
   Then create a fresh pool via **Storage Pools -> Create Pool** in the WebUI. It will be 100% natively compatible with Debian 13.

---

## HDD Standby & Power Management Guide

Debian NAS was designed from the ground up to ensure **real, reliable HDD spindown and standby**:

1. **Non-Intrusive Status Telemetry:**
   Dashboard and disk status checks only use `smartctl -n standby -i <disk>` and `hdparm -C <disk>`. These read status from the controller cache **without** waking sleeping drive spindles.
2. **S.M.A.R.T. Daemon Protection (`smartd`):**
   The background health monitor (`smartd`) in `/etc/smartd.conf` is automatically configured with `-n standby`:
   ```text
   DEVICESCAN -d removable -n standby -m root -M exec /usr/share/smartmontools/smartd-runner
   ```
   This prevents drives from waking up every 30 minutes for health checks.
3. **ZFS `atime=off`:**
   All datasets created via the WebUI or installer have `atime=off` enabled. Read accesses do not produce metadata writes that keep disks awake.
4. **Spindown Timers via `hd-idle`:**
   `/etc/default/hd-idle` manages the default spindown timeout (default: 1800 seconds = 30 minutes). The WebUI also allows per-disk timer configuration (Always On, 5m, 10m, 15m, 30m, 1h, 2h).
5. **Protection Against ZFS "SUSPENDED" on Wake-Up (SCSI Device Timeout & failmode):**
   * **The Challenge:** High-capacity helium enterprise HDDs (12TB–24TB) contain 8–10 spinning platters. Accelerating the spindle motor from 0 RPM to full speed takes **12 to 18 seconds**. By default, the Linux kernel aborts pending I/O operations after 30 seconds if a SATA handshake is delayed. This causes OpenZFS to encounter temporary I/O errors and suspend the pool (`failmode=wait`), freezing access (e.g. streaming to Jellyfin via NFS).
   * **The Solution in Debian NAS:**
     1. **Automatic 180s SCSI Block Timeout & `allow_restart=1`:** The kernel block device timeout (`/sys/block/sdX/device/timeout`) is set to **180 seconds** and `allow_restart` (`/sys/block/sdX/device/allow_restart`) is set to **`1`** via `/etc/udev/rules.d/99-hdd-timeout.rules`. When a drive behind a SAS HBA (such as an LSI 9500-8i) reports `Sense Key: Not Ready` while spinning up, Linux automatically issues a motor start command and waits patiently for full operating speed instead of throwing an I/O error to ZFS.
     2. **SATA ALPM set to `max_performance`:** Prevents SATA physical link power-saving states from dropping the connection while the drive is sleeping, avoiding `COMRESET` dropouts on wake-up.
     3. **Pool `failmode=wait` Enforced:** All pools are configured with `failmode=wait` to queue I/O requests safely during spin-up.
     4. **1-Click Resume:** If a pool is ever suspended, it can be revived instantly with one click on **⚡ Resume Pool** (or via `zpool clear <pool>`).
6. **Global APM & EPC Disabling (Preventing Firmware-Driven Wake-Ups):**
   * **The Challenge:** Modern SATA and enterprise HDDs feature internal power management standards:
     1. **APM (Advanced Power Management):** Legacy ATA standard (e.g. WD Red, desktop HDDs).
     2. **EPC (Extended Power Conditions):** Modern ATA/SCSI standard (e.g. WD Ultrastar / Red Plus, Seagate Exos / IronWolf).
     Both technologies contain internal firmware timers (such as cyclic head parking or 30-minute wake-up cycles) that conflict with OS-level `hd-idle` management and spin up drives unexpectedly. Because drives reset these volatile settings after a reboot or power loss, disabling them must be automated at boot.
   * **Western Digital White Paper Reference (*Storage Power Efficiency Improvement With HDD Idle Modes*):**
     Western Digital documents 4 discrete EPC idle states for enterprise drives:
     | Mode | Description | Wake-up Latency | Power Draw (SATA) | WD Default Timer |
     | :--- | :--- | :--- | :--- | :--- |
     | **Idle_A** | Electronics throttled, spindle at full RPM | **0 s** (instant) | ~5.7 W | 2 seconds |
     | **Idle_B** | Spindle at 7200 RPM, heads parked (*Unloaded*) | **1.5 s** | ~3.8 W | **10 minutes (SATA)** |
     | **Idle_C / Standby_Y** | Low spindle RPM, heads parked | **4 s** | ~3.3 W | Disabled (*Never*) |
     | **Standby_Z** | **Full spindown (0 RPM)**, motor stopped | **15 s** | **~1.3 W** (-77% savings) | Disabled (*Never*) |

     > [!IMPORTANT]
     > **Endurance Limits:** Enterprise HDDs are rated for approximately **600,000 load/unload cycles** (head parking from `Idle_B`) and **50,000 start/stop cycles** (`Standby_Z`). Aggressive, short spindown timers (< 5 min) cause unnecessary mechanical wear. Debian NAS uses a balanced 30-minute timer via `hd-idle` and disables conflicting internal firmware timers (`Idle_B` auto-timers).

   * **Solution in Debian NAS:**
     * **Autostart Cronjob:** A `@reboot` root cronjob globally disables APM and EPC timers across all block devices on boot:
       ```bash
       @reboot for dev in /dev/sd[a-z]; do /usr/sbin/smartctl -s apm,off $dev 2>/dev/null; which sdparm >/dev/null 2>&1 && sdparm --flexible --set=STANDBY=0 $dev 2>/dev/null || true; done
       ```
     * **WebUI & Backend Detection:** Under **Physical Disks & S.M.A.R.T.**, the backend automatically detects whether a disk supports APM or EPC and allows targeted control or disabling.

---

## Network Services & Windows Discovery

* **Windows 10/11 Explorer Network Discovery (`wsdd2` & `nmbd`):**
  On Debian 13 (Trixie), `wsdd2` provides native WSD + LLMNR network discovery and reads your configured **Workgroup** and **NetBIOS Name** directly from `/etc/samba/smb.conf`. Combined with `nmbd` Local Master Browser announcements, your NAS appears cleanly under "Network" in Windows File Explorer.
* **Enterprise Samba (SMB) Service & Printer/Scanner Support:**
  Global service parameters (`/etc/nas/smb_global.json` & `/etc/samba/smb.conf`) and per-share definitions (`/etc/samba/nas.d/*.conf` -> `/etc/samba/nas-shares.conf`) are validated via `testparm -s` and hot-reloaded without dropping active SMB sessions. Supports Scan-to-SMB printers/scanners (`NTLMv1` auth, `oplocks = no`, `force user`, IP `hosts allow`), granular RW/RO user lists, Access-Based Share Enumeration (`ABE`), Recycle Bin (`vfs_recycle`), `kernel change notify`, and macOS Time Machine backups.
* **NFS Kernel Server (TrueNAS-Grade):**
  Global settings in `/etc/nas/nfs_global.json` & `/etc/nfs.conf` (`NFSv3`, `NFSv4 / 4.1 / 4.2`, `nfsd` threads, `manage-gids`, Bind IP) and exports in `/etc/exports.d/nas.exports` reloaded live via `exportfs -ra`. Supports Proxmox/Kubernetes/Media presets, `sync`/`async`, `no_root_squash`/`root_squash`/`all_squash` (`anonuid`/`anongid`), `sec=sys|krb5|krb5i|krb5p`, `crossmnt`, `insecure`, and enable/disable toggles.

---

## ZFS Snapshot Management & Pagination

* **Pool-Based Grouping:** Snapshots are automatically organized by storage pool in distinct tables.
* **Server-Side Pagination:** To keep the browser responsive even with hundreds of snapshots, the backend delivers **10 snapshots per page** with full pagination controls.
* **Live Search & Actions:** Search snapshots by name or dataset in real time, with 1-click **Rollback**, **Clone**, and **Destroy** actions.

---

## Cloud Sync & Hetzner Storage Box Guide (TrueNAS-Style Offsite Replication)

Debian NAS features a high-performance **Cloud Sync subsystem modeled after TrueNAS SCALE**, powered directly by the native **Rclone engine** on Debian (no Docker or virtualization overhead). It provides automated, encrypted offsite replication for your ZFS datasets to remote targets like **Hetzner Storage Box**, WebDAV/Nextcloud, Amazon S3, or Backblaze B2.

```mermaid
flowchart LR
    A["Local ZFS Dataset<br/>(/mnt/SSD-MIRROR/mail-archiver)"] --> B["Debian NAS Daemon<br/>(cs_crypt Overlay)"]
    B -- "AES-256 Encryption<br/>(Zero-Knowledge)" --> C["Rclone Engine<br/>(--create-empty-src-dirs)"]
    C -- "SFTP (Port 23 / 22)" --> D["Hetzner Storage Box<br/>(/home/backup/SSD-MIRROR/mail-archiver)"]
```

---

### 1. Setting Up Cloud Credentials (Example: Hetzner Storage Box SFTP)

Hetzner Storage Boxes offer cost-effective, high-availability storage with native SFTP/SSH access.

1. Navigate to **Cloud Sync Tasks** in the WebUI and click **+ Add Credential**.
2. Select **Provider:** `Hetzner Storage Box / SFTP`.
3. Fill in your connection details:
   * **Name:** A unique identifier without spaces (e.g. `Hetzner` or `StorageBox`).
   * **Host:** Your assigned hostname, e.g. `uXXXXXX.your-storagebox.de`.
   * **User:** Your Storage Box username, e.g. `uXXXXXX`.
   * **Port:** Default is `23` (Hetzner SFTP port) or `22`.
   * **Password:** Your Storage Box password or SSH key.
4. **Automatic Host Key Protection:** Debian NAS automatically configures `known_hosts_file=none`. This prevents background sync jobs from hanging on interactive SSH fingerprint prompts.
5. Click **Test Connection** to verify connectivity live, then save with **Save Credential**.

---

### 2. Configuring a Cloud Sync Task

In the *Cloud Sync Tasks* section, click **Add** to create a new task:

| Field | Description & Best Practices |
| :--- | :--- |
| **Description / Task Name** | A meaningful name (e.g. `Mail-Archiver -> Hetzner Backup`). |
| **Direction** | **`PUSH (Local NAS → Cloud)`** for offsite backups.<br/>**`PULL (Cloud → Local NAS)`** for disaster recovery and restore. |
| **Transfer Mode** | **`COPY (Safe - copy new/changed files only)`**: Copies new and modified files. Remote files are never deleted. Ideal for immutable long-term backups.<br/>**`SYNC (Exact mirror)`**: Exact 1:1 mirror. Files deleted locally are also removed from remote storage.<br/>**`MOVE`**: Moves files (deletes local source files after successful upload). |
| **Local Source Dataset** | The ZFS dataset to back up (e.g. `/mnt/SSD-MIRROR/Test`). The backend automatically normalizes paths to the correct `/mnt/` mount point (*Self-Healing*). |
| **Remote Credential** | The remote destination configured earlier (e.g. `Hetzner (sftp)`). |
| **Remote Folder / Subpath** | Destination directory on remote storage (e.g. `/backup/SSD-MIRROR/Test`). |
| **Bandwidth Limit** | Optional upload throttle (e.g. `50M` for 50 MB/s, `10M`, or `0` for unlimited). |
| **Frequency / Schedule** | Cron schedule (e.g. *Daily at 02:00 AM* or custom intervals). |

---

### 3. ZFS Dataset Hierarchy Mapping & Empty Folders

By default, Rclone transfers the **contents** of a source folder. Specifying `/backup` as the destination would dump the contents of `/mnt/SSD-MIRROR/Test/` directly into `/backup/` on the Storage Box, losing the folder name.

Debian NAS solves this with **automated path hierarchy**:
* Selecting a source dataset (e.g. `/mnt/SSD-MIRROR/Test`) automatically populates:
  $$\text{Remote Subpath} = \text{/backup/} + \langle\text{Pool}\rangle + \text{/} + \langle\text{Dataset}\rangle$$
* Example: `/mnt/SSD-MIRROR/Test` is mapped to `/backup/SSD-MIRROR/Test`, creating a clean directory structure on remote storage:
  ```text
  /home/backup/
  └── SSD-MIRROR/
      ├── mail-archiver/
      │   └── ...
      └── Test/
          └── Test/
  ```
* **Button `🔄 Dataset Path`:** Recalculates the optimal remote path with one click if the source dataset is changed later.
* **Empty Folders (`--create-empty-src-dirs`):** Automatically creates empty directories and newly created, empty ZFS datasets on remote storage.

---

### 4. Zero-Knowledge Client-Side Encryption (AES-256 Rclone Crypt)

Debian NAS protects your data on third-party cloud servers with true **client-side encryption**. Data is encrypted in memory before leaving the NAS; cloud providers only store unreadable ciphertext blocks.

#### How It Works Under the Hood
When **🔒 Client-Side Encryption** is enabled, the daemon dynamically creates an in-memory Rclone Crypt overlay (`cs_crypt_<taskID>`) that transparently encrypts data streams on the fly.

#### Key Management
* **Encryption Password:** Primary passphrase. In the edit dialog, the stored password can be revealed using the **👁️ Show / Hide** icon.
* **Master Salt:** A second, independent salt (Passphrase 2) to protect against dictionary and rainbow-table attacks.

#### Filename Encryption Modes
1. **`Off (Plain Names)` (Recommended for Hetzner Storage Box):**
   * **File Contents:** Cryptographically encrypted with **AES-256-CTR**. No one at Hetzner can read file contents.
   * **Folder & File Names:** Remain in plain text (`invoice_2026.pdf`, `Test/`, `mail-archiver/`).
   * **Benefit:** You can browse folder trees easily via SSH (`ls -la`), SFTP, or the Hetzner web file manager, while contents remain 100% protected.
2. **`Standard`:**
   * Both file contents and directory names are fully encrypted with **AES-256-EME** (e.g. `7k9f2b8a.../3p8m1c...`).
   * **Benefit:** Maximum confidentiality — third parties cannot infer file types or names.
3. **`Obfuscate`:**
   * Simple character obfuscation for targets with length or character set constraints.

---

### 5. Task Control, ZFS Snapshot Consistency, Transfer Log & Instant Abort

* **TrueNAS-Style ZFS Snapshot Uploads (`use_snapshot`):** Enable **Take ZFS Snapshot before Upload** on PUSH tasks so Debian NAS atomically creates a temporary recursive read-only ZFS snapshot (staging parent + child datasets cleanly under `/run/nas-cloudsync-snap`), uploads from that frozen point-in-time state without app/SMB write conflicts, and unmounts/destroys the temporary snapshot immediately after completion or abort.
* **Clickable Per-Job Transfer Log:** Click any Cloud Sync / Restore job in the Notification Center bell or Cloud Sync table to inspect up to 500 recorded file operations (`Copied (new)`, `Copied (replaced existing)`, `Deleted`, `Skipped`) with live search/filtering (`GET /api/v1/cloudsync/jobs/details`).
* **Dry-Run Mode (`DRY`):** Simulates the transfer (`--dry-run`) without writing any files to verify the exact transfer list.
* **Instant Abort (`Abort`):** Immediately stops running uploads using OS signals (`SIGTERM` / `SIGKILL` / `pkill`) and transitions task state cleanly to `FAILED (Aborted by user)`.
* **Error Tooltips:** Hovering over a red `Failed` badge displays a detailed tooltip with the exact Rclone exit status and log output.

---

### 6. Disaster Recovery & Data Restore

If your NAS fails or data is accidentally lost, backups can be restored in two ways:

#### Method A: Via Debian NAS WebUI (1-Click Restore or PULL Task)
* **1-Click Restore:** Open the **`⋮` Actions** menu on any existing Cloud Sync task and click **Restore from Cloud** — missing or modified files are safely downloaded and decrypted in non-destructive `COPY` mode without deleting local files.
* **Dedicated PULL Task:** Create a task with **Direction:** `PULL (Cloud → Local NAS)`, select your remote subpath and local ZFS dataset, enter your encryption password and master salt, and click **Run Now**.

#### Method B: Standalone Restore via Rclone CLI (Any PC / Mac / Linux)
Because Debian NAS uses standard Rclone Crypt (`password` + `password2`), you are **never locked in** and can restore files on any computer:

```bash
# 1. Install Rclone
sudo apt update && sudo apt install -y rclone

# 2. Configure Hetzner remote
rclone config create Hetzner sftp \
    host="uXXXXXX.your-storagebox.de" \
    user="uXXXXXX" \
    port=23 \
    pass="YOUR_STORAGEBOX_PASSWORD" \
    known_hosts_file="none"

# 3. Configure Crypt overlay (set filename_encryption="off" directory_name_encryption="false" if plain names was used)
rclone config create RestoreCrypt crypt \
    remote="Hetzner:backup/SSD-MIRROR/mail-archiver" \
    password="YOUR_ENCRYPTION_PASSWORD" \
    password2="YOUR_MASTER_SALT" \
    filename_encryption="off" \
    directory_name_encryption="false"

# 4. Restore files transparently decrypted
rclone copy RestoreCrypt: /mnt/RESTORE/mail-archiver -P --create-empty-src-dirs
```

---

## Tailwind CSS & Styling (Zero Node.js)

The project uses Tailwind CSS v4 via the official **Standalone CLI** from Tailwind Labs:

### Linux / Debian:
```bash
make css         # Compile and minify tailwind.css
make watch-css   # Live watcher: automatically recompiles on template edits
```

### Windows (PowerShell):
```powershell
.\scripts\build-css.ps1         # One-off build
.\scripts\build-css.ps1 -Watch  # Live watcher
```

The compiled `tailwind.css` is committed directly to the repository and embedded into the binary at `go build` time.

---

## Local Development (Mock Mode)

You can run the daemon on any development workstation (including Windows and macOS without ZFS) in **Mock Mode**:

```bash
cd backend
go run cmd/nasd/main.go -mock -port 8080
```
Then navigate to `http://localhost:8080`. The WebUI will simulate disks, ZFS pools, network rates, and S.M.A.R.T. metrics entirely in memory.

---

## Running Backend Unit Tests

The backend includes a comprehensive test suite covering ZFS, disk standby, shares, permissions, templates, and UI endpoints:

```bash
cd backend
go test -v ./...
```
