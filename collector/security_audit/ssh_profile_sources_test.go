package securityaudit

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// TestOfficialSSHProfileEvidence binds published profiles to checked-in functional evidence and official provenance.
func TestOfficialSSHProfileEvidence(t *testing.T) {
	content, err := os.ReadFile("ssh_profile_sources.json")
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Entries []struct {
			ProgramType        string `json:"programType"`
			Arch               string `json:"arch"`
			BuildID            string `json:"buildId"`
			ParseStatus        string `json:"parseStatus"`
			FunctionalStatus   string `json:"functionalStatus"`
			VerificationReport string `json:"verificationReport"`
			VerificationSHA    string `json:"verificationReportSha256"`
			BinaryPackage      struct {
				URL string `json:"url"`
				SHA string `json:"sha256"`
			} `json:"binaryPackage"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(content, &manifest); err != nil {
		t.Fatal(err)
	}
	library, err := os.ReadFile("../../ebpfConfig.json")
	if err != nil {
		t.Fatal(err)
	}
	profiles, err := parseSSHProfiles(library)
	if err != nil {
		t.Fatal(err)
	}
	verified := 0
	for _, entry := range manifest.Entries {
		if entry.FunctionalStatus != "passed" {
			continue
		}
		verified++
		if entry.ParseStatus != "success" || entry.BinaryPackage.URL == "" || entry.BinaryPackage.SHA == "" {
			t.Fatal("published profile lacks official provenance")
		}
		path := filepath.Clean(entry.VerificationReport)
		if filepath.Dir(path) != "profile_verification" {
			t.Fatal("verification report must be in the evidence directory")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		checksum := sha256.Sum256(data)
		if hex.EncodeToString(checksum[:]) != entry.VerificationSHA {
			t.Fatalf("evidence changed without source manifest update: %s", path)
		}
		var evidence struct {
			BuildID     string            `json:"buildId"`
			Arch        string            `json:"arch"`
			ProgramType string            `json:"programType"`
			ProfileSHA  string            `json:"profileSha256"`
			Scenarios   map[string]string `json:"scenarios"`
			Attachment  string            `json:"probeAttachment"`
		}
		if err := json.Unmarshal(data, &evidence); err != nil {
			t.Fatal(err)
		}
		if evidence.BuildID != entry.BuildID || evidence.Arch != entry.Arch || evidence.ProgramType != entry.ProgramType || evidence.Attachment != "passed" {
			t.Fatalf("evidence identity mismatch: %s", path)
		}
		for _, name := range []string{"ordinary", "alias", "builtin", "repeated", "multiline", "two_sessions"} {
			if evidence.Scenarios[name] != "passed" {
				t.Fatalf("missing functional scenario %s: %s", name, path)
			}
		}
		profile := profiles[sshProfileKey{entry.ProgramType, entry.Arch, entry.BuildID}]
		if profile == nil {
			t.Fatalf("verified profile missing from library: %s", path)
		}
		// Canonical map ordering matches the maintenance tool's semantic profile checksum.
		encoded, _ := json.Marshal(sshProfileConfigFor(profile))
		var object map[string]any
		if err := json.Unmarshal(encoded, &object); err != nil {
			t.Fatal(err)
		}
		canonical, err := json.Marshal(object)
		if err != nil {
			t.Fatal(err)
		}
		checksum = sha256.Sum256(canonical)
		if hex.EncodeToString(checksum[:]) != evidence.ProfileSHA {
			t.Fatalf("profile differs from the functionally tested addresses: %s", path)
		}
	}
	if verified == 0 {
		t.Fatal("source matrix contains no functionally verified profiles")
	}
}
