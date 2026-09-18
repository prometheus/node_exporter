package securityaudit

import "testing"

// TestChooseCompatibility locks the supported kernel capability matrix independently of privilege.
func TestChooseCompatibility(t *testing.T) {
	tests := []struct {
		name        string
		trampoline  bool
		inetABI     inetCSKAcceptABI
		fileABI     bool
		wantFile    fileBackend
		wantNetwork networkBackend
	}{
		{"5.10 amd64 upstream ABI", true, inetCSKAcceptV4, true,
			fileBackendTracing, networkBackendFexitV4},
		{"5.10 arm64 without trampoline", false, inetCSKAcceptV4, false,
			fileBackendKprobe, networkBackendKretprobe},
		{"5.10 arm64 vendor trampoline backport", true, inetCSKAcceptV4, true,
			fileBackendTracing, networkBackendFexitV4},
		{"6.10 latest ABI", true, inetCSKAcceptV2, true,
			fileBackendTracing, networkBackendFexitV2},
		{"vendor file signature mismatch", true, inetCSKAcceptV2, false,
			fileBackendKprobe, networkBackendFexitV2},
		{"unknown network ABI", true, inetCSKAcceptUnknown, true,
			fileBackendTracing, networkBackendKretprobe},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			profile := chooseCompatibility(moduleFile|moduleNetwork, test.trampoline,
				test.inetABI, test.fileABI)
			if profile.fileBackend != test.wantFile || profile.networkBackend != test.wantNetwork {
				t.Fatalf("backends = %s/%s, want %s/%s", profile.fileBackend,
					profile.networkBackend, test.wantFile, test.wantNetwork)
			}
		})
	}
}

// TestBackendCandidates verifies that a failed preferred hook never causes a silent module drop.
func TestBackendCandidates(t *testing.T) {
	preferred := compatibilityProfile{fileBackend: fileBackendTracing, networkBackend: networkBackendFexitV4}
	candidates := backendCandidates(preferred, moduleFile|moduleNetwork)
	if len(candidates) != 4 {
		t.Fatalf("candidate count = %d, want 4", len(candidates))
	}
	want := [][2]string{
		{"fentry_fexit", "fexit_v4"},
		{"fentry_fexit", "kretprobe"},
		{"kprobe_kretprobe", "fexit_v4"},
		{"kprobe_kretprobe", "kretprobe"},
	}
	for index, candidate := range candidates {
		got := [2]string{candidate.fileBackend.String(), candidate.networkBackend.String()}
		if got != want[index] {
			t.Fatalf("candidate[%d] = %v, want %v", index, got, want[index])
		}
	}
}
