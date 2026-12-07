package system

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const maxBackupArchiveBytes = 16 << 20 // 16 MiB

var exactBackupFiles = []string{
	"/etc/samba/smb.conf",
	"/etc/samba/nas-shares.conf",
	"/etc/exports.d/nas.exports",
	"/etc/nfs.conf",
	"/etc/network/interfaces.d/nas-ui.conf",
	"/etc/default/hd-idle",
	"/etc/modprobe.d/zfs.conf",
}

var backupDirs = []string{
	"/etc/nas",
	"/etc/nas/tls",
	"/etc/samba/conf.d",
}

type BackupManifest struct {
	Version   string   `json:"version"`
	Hostname  string   `json:"hostname"`
	CreatedAt string   `json:"created_at"`
	Files     []string `json:"files"`
}

func isAllowedBackupTargetPath(relOrAbs string) (string, bool) {
	clean := filepath.ToSlash(filepath.Clean("/" + strings.TrimLeft(relOrAbs, "/")))
	if strings.Contains(clean, "..") || clean == "/" {
		return "", false
	}
	for _, ex := range exactBackupFiles {
		if clean == ex {
			return clean, true
		}
	}
	for _, dir := range backupDirs {
		if strings.HasPrefix(clean, dir+"/") {
			return clean, true
		}
	}
	return "", false
}

// CreateConfigBackupArchive bundles NAS configuration files (JSON stores, Samba, NFS, Network, ZFS ARC, TLS)
// into a standard gzipped tar archive with a manifest.
func CreateConfigBackupArchive(mockMode bool) (archiveBytes []byte, filename string, err error) {
	host, _ := os.Hostname()
	if host == "" {
		host = "debian-nas"
	}
	filename = fmt.Sprintf("debian-nas-config-%s-%s.tar.gz", host, time.Now().Format("20060102-150405"))

	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)

	var included []string
	addBytes := func(tarName string, data []byte, mode int64) error {
		hdr := &tar.Header{
			Name:    strings.TrimPrefix(filepath.ToSlash(tarName), "/"),
			Mode:    mode,
			Size:    int64(len(data)),
			ModTime: time.Now(),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if _, err := tw.Write(data); err != nil {
			return err
		}
		included = append(included, "/"+hdr.Name)
		return nil
	}

	if mockMode || runtime.GOOS != "linux" {
		_ = addBytes("/etc/nas/config.json", []byte(`{"port":8080,"storage_path":"/etc/nas"}`+"\n"), 0600)
		_ = addBytes("/etc/nas/smb_global.json", []byte(`{"workgroup":"WORKGROUP","min_protocol":"SMB2"}`+"\n"), 0600)
		_ = addBytes("/etc/nas/nfs_global.json", []byte(`{"enable_v3":true,"enable_v4":true,"threads":8}`+"\n"), 0600)
	} else {
		for _, p := range exactBackupFiles {
			if data, err := os.ReadFile(p); err == nil {
				info, _ := os.Stat(p)
				mode := int64(0644)
				if info != nil {
					mode = int64(info.Mode().Perm())
				}
				if wErr := addBytes(p, data, mode); wErr != nil {
					_ = tw.Close()
					_ = gw.Close()
					return nil, "", wErr
				}
			}
		}
		for _, dir := range backupDirs {
			entries, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			for _, ent := range entries {
				if ent.IsDir() || !ent.Type().IsRegular() || strings.HasSuffix(ent.Name(), ".tmp") {
					continue
				}
				full := filepath.ToSlash(filepath.Join(dir, ent.Name()))
				data, rErr := os.ReadFile(full)
				if rErr != nil {
					continue
				}
				info, _ := ent.Info()
				mode := int64(0600)
				if info != nil {
					mode = int64(info.Mode().Perm())
				}
				if wErr := addBytes(full, data, mode); wErr != nil {
					_ = tw.Close()
					_ = gw.Close()
					return nil, "", wErr
				}
			}
		}
	}

	manifest := BackupManifest{
		Version:   "1.0",
		Hostname:  host,
		CreatedAt: time.Now().Format(time.RFC3339),
		Files:     included,
	}
	if mBytes, err := json.MarshalIndent(manifest, "", "  "); err == nil {
		_ = tw.WriteHeader(&tar.Header{
			Name:    "manifest.json",
			Mode:    0644,
			Size:    int64(len(mBytes)),
			ModTime: time.Now(),
		})
		_, _ = tw.Write(mBytes)
	}

	if err := tw.Close(); err != nil {
		return nil, "", err
	}
	if err := gw.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), filename, nil
}

// ValidateAndExtractConfigBackup parses and strictly validates a .tar.gz config archive and writes files on Linux.
func ValidateAndExtractConfigBackup(raw []byte, mockMode bool) ([]string, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("empty backup archive")
	}
	if len(raw) > maxBackupArchiveBytes {
		return nil, fmt.Errorf("backup archive exceeds 16 MiB limit")
	}

	gr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("invalid gzip archive: %w", err)
	}
	defer gr.Close()

	tr := tar.NewReader(io.LimitReader(gr, maxBackupArchiveBytes))
	type extractedFile struct {
		target string
		data   []byte
		mode   os.FileMode
	}
	var files []extractedFile
	var totalUncompressed int64

	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("corrupt tar entry: %w", err)
		}
		if hdr.Typeflag == tar.TypeDir {
			continue
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			return nil, fmt.Errorf("disallowed archive entry type for '%s' (symlinks/devices not allowed)", hdr.Name)
		}
		cleanName := filepath.ToSlash(filepath.Clean(hdr.Name))
		if cleanName == "manifest.json" {
			continue
		}
		targetPath, ok := isAllowedBackupTargetPath(cleanName)
		if !ok {
			return nil, fmt.Errorf("archive contains disallowed path '%s'", hdr.Name)
		}
		if hdr.Size < 0 || hdr.Size > maxBackupArchiveBytes {
			return nil, fmt.Errorf("entry '%s' has invalid size", hdr.Name)
		}
		totalUncompressed += hdr.Size
		if totalUncompressed > maxBackupArchiveBytes {
			return nil, fmt.Errorf("decompressed archive exceeds 16 MiB safety limit")
		}
		data, rErr := io.ReadAll(io.LimitReader(tr, hdr.Size+1))
		if rErr != nil {
			return nil, rErr
		}
		mode := os.FileMode(hdr.Mode & 0777)
		if mode == 0 {
			mode = 0600
		}
		files = append(files, extractedFile{target: targetPath, data: data, mode: mode})
	}

	if len(files) == 0 {
		return nil, fmt.Errorf("backup archive contained no valid NAS configuration files")
	}

	restoredPaths := make([]string, 0, len(files))
	for _, f := range files {
		restoredPaths = append(restoredPaths, f.target)
		if mockMode || runtime.GOOS != "linux" {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(f.target), 0755); err != nil {
			return restoredPaths, fmt.Errorf("failed creating dir for %s: %w", f.target, err)
		}
		tmp := f.target + ".tmp"
		if err := os.WriteFile(tmp, f.data, f.mode); err != nil {
			return restoredPaths, fmt.Errorf("failed writing %s: %w", f.target, err)
		}
		if err := os.Rename(tmp, f.target); err != nil {
			_ = os.Remove(tmp)
			return restoredPaths, fmt.Errorf("failed committing %s: %w", f.target, err)
		}
	}
	return restoredPaths, nil
}
