package securityaudit

import (
	"bytes"
	"debug/elf"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

type sshAutoCacheEntry struct {
	fingerprint string
	checkedAt   time.Time
	check       SSHProfileCheck
}

// sshProfileResolver owns one runner's automatic cache, offline fallback and diagnostic snapshot.
type sshProfileResolver struct {
	offline         sshProfiles
	logger          *log.Logger
	reportPath      string
	cache           map[string]sshAutoCacheEntry
	checks          map[string]SSHProfileCheck
	lastReport      []byte
	discover        func(string, string, string, string, string) SSHProfileCheck
	now             func() time.Time
	offlineError    string
	lastReportError string
}

// newSSHProfileResolver keeps auto-check diagnostics beside the configured output template.
func newSSHProfileResolver(output string, offline sshProfiles, logger *log.Logger) *sshProfileResolver {
	dir := "."
	if output != "-" {
		dir = filepath.Dir(output)
	}
	path := filepath.Join(dir, "ssh_profile_autocheck.txt")
	if output != "-" {
		left, _ := filepath.Abs(path)
		right, _ := filepath.Abs(output)
		if left == right {
			path = ""
		}
	}
	return &sshProfileResolver{offline: offline, logger: logger, reportPath: path,
		cache: map[string]sshAutoCacheEntry{}, checks: map[string]SSHProfileCheck{}, discover: discoverSSHProfile, now: time.Now}
}

// sshFileFingerprint includes missing candidates so installation of matching debuginfo invalidates a failure.
func sshFileFingerprint(paths []string) string {
	var result strings.Builder
	for _, path := range paths {
		label := path
		if strings.HasPrefix(path, "/proc/self/fd/") {
			label = "pinned-executable"
		}
		fmt.Fprintf(&result, "%s:", label)
		if info, err := os.Stat(path); err == nil {
			fmt.Fprintf(&result, "%d:%d;", info.Size(), info.ModTime().UnixNano())
			if stat, ok := info.Sys().(*syscall.Stat_t); ok {
				fmt.Fprintf(&result, "%d:%d;", stat.Dev, stat.Ino)
			}
		} else {
			result.WriteString("missing;")
		}
	}
	return result.String()
}

// resolve returns one complete automatic or offline profile; it never combines their fields.
func (r *sshProfileResolver) resolve(path, debugPath, role, identity string) (*sshProfile, error) {
	file, err := elf.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	candidates := append([]string{path}, sshDebugCandidates(file, debugPath)...)
	fingerprint := sshFileFingerprint(candidates)
	entry, exists := r.cache[identity]
	if !exists || entry.fingerprint != fingerprint || (entry.check.AutoStatus != "success" && r.now().Sub(entry.checkedAt) >= time.Minute) {
		check := r.discover(path, debugPath, role, "", "")
		if check.AutoStatus != "success" {
			check.OfflineError = "no exact build ID match"
			if r.offlineError != "" {
				check.OfflineError = r.offlineError
			}
			if profile := r.offline.lookup(file, role); profile != nil {
				if err := validateSSHProfileAddresses(file, profile); err == nil {
					check.Profile, check.SelectedSource = sshProfileConfigFor(profile), "offline"
					check.OfflineError = ""
				} else {
					check.OfflineError = err.Error()
				}
			}
		}
		entry = sshAutoCacheEntry{fingerprint: fingerprint, checkedAt: r.now(), check: check}
		// Bound resources even on hosts with rapid shell package churn.
		if len(r.cache) >= 1024 && !exists {
			return nil, fmt.Errorf("automatic_profile_cache_limit=1024")
		}
		r.cache[identity] = entry
	}
	check := entry.check
	changed := true
	// An unchanged failed attempt must not rewrite the report just because it was retried.
	if previous, ok := r.checks[identity]; ok {
		comparison := check
		comparison.CheckedAt = previous.CheckedAt
		left, _ := json.Marshal(comparison)
		right, _ := json.Marshal(previous)
		if bytes.Equal(left, right) {
			changed = false
			check.CheckedAt = previous.CheckedAt
		}
	}
	r.checks[identity] = check
	if err := r.writeReport(); err != nil {
		if err.Error() != r.lastReportError {
			r.logger.Printf("security_audit SSH autocheck report failed: path=%q error=%q", r.reportPath, err)
		}
		r.lastReportError = err.Error()
	} else {
		r.lastReportError = ""
	}
	if changed {
		r.logger.Printf("security_audit SSH profile selected: source=%s path=%q build_id=%s automatic_error=%q offline_error=%q", check.SelectedSource, check.Path, check.BuildID, check.AutoError, check.OfflineError)
	}
	if check.Profile == nil {
		return nil, fmt.Errorf("automatic_profile_failed=%q offline_profile_unavailable=%q build_id=%s", check.AutoError, check.OfflineError, check.BuildID)
	}
	profile, err := check.Profile.validate()
	if err != nil {
		return nil, err
	}
	return profile, nil
}

// writeReport atomically replaces a stable JSON snapshot and leaves the audit stream untouched.
func (r *sshProfileResolver) writeReport() error {
	if r.reportPath == "" {
		return fmt.Errorf("autocheck report conflicts with configured audit output")
	}
	report := struct {
		Checks   []SSHProfileCheck   `json:"checks"`
		Profiles []*sshProfileConfig `json:"sshProfiles"`
	}{Checks: []SSHProfileCheck{}, Profiles: []*sshProfileConfig{}}
	keys := make([]string, 0, len(r.checks))
	for key := range r.checks {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	seen := map[string]bool{}
	for _, key := range keys {
		check := r.checks[key]
		report.Checks = append(report.Checks, check)
		if p := check.Profile; p != nil {
			id := p.ProgramType + ":" + p.Arch + ":" + p.BuildID
			if !seen[id] {
				report.Profiles = append(report.Profiles, p)
				seen[id] = true
			}
		}
	}
	content, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	content = append(content, '\n')
	if bytes.Equal(content, r.lastReport) {
		return nil
	}
	if err := sshAtomicWrite(r.reportPath, content); err != nil {
		return err
	}
	r.lastReport = content
	return nil
}

// sshAtomicWrite writes a complete same-directory file before replacing the published snapshot.
func sshAtomicWrite(path string, content []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".ssh-profile-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := file.Chmod(0644); err != nil {
		file.Close()
		return err
	}
	if _, err := file.Write(content); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
