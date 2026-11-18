package securityaudit

import (
	"bytes"
	"debug/elf"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
)

type sshELFSources struct {
	executable *elf.File
	files      []*elf.File
	paths      []string
	candidates []string
}

// sshDebugCandidates returns local-only locations, including the target process's root.
func sshDebugCandidates(file *elf.File, path string) []string {
	var candidates []string
	id := hex.EncodeToString(sshELFBuildID(file))
	if len(id) < 4 {
		return candidates
	}
	roots := []string{""}
	if index := strings.Index(path, "/root/"); index >= 0 {
		roots = append(roots, path[:index+5])
	}
	for _, root := range roots {
		candidates = append(candidates, filepath.Join(root, "/usr/lib/debug/.build-id", id[:2], id[2:]+".debug"))
	}
	if section := file.Section(".gnu_debuglink"); section != nil {
		if data, err := section.Data(); err == nil {
			if end := bytes.IndexByte(data, 0); end > 0 {
				name := string(data[:end])
				if filepath.Base(name) == name {
					dir := filepath.Dir(path)
					candidates = append(candidates, filepath.Join(dir, name), filepath.Join(dir, ".debug", name))
					for _, root := range roots {
						candidates = append(candidates, filepath.Join(root, "/usr/lib/debug", dir, name))
					}
				}
			}
		}
	}
	return candidates
}

// openSSHELFSources pins the executable and accepts external symbols only with an identical build ID.
func openSSHELFSources(path, debugPath, explicitDebug string) (*sshELFSources, error) {
	file, err := elf.Open(path)
	if err != nil {
		return nil, err
	}
	s := &sshELFSources{executable: file, files: []*elf.File{file}, paths: []string{debugPath}}
	if file.Class != elf.ELFCLASS64 || file.Data != elf.ELFDATA2LSB ||
		(file.Machine != elf.EM_X86_64 && file.Machine != elf.EM_AARCH64) ||
		(file.Type != elf.ET_EXEC && file.Type != elf.ET_DYN) {
		s.Close()
		return nil, fmt.Errorf("unsupported ELF ABI")
	}
	s.candidates = sshDebugCandidates(file, debugPath)
	if explicitDebug != "" {
		s.candidates = append([]string{explicitDebug}, s.candidates...)
	}
	id := sshELFBuildID(file)
	seen := map[string]bool{path: true}
	for _, candidate := range s.candidates {
		if seen[candidate] {
			continue
		}
		seen[candidate] = true
		debug, err := elf.Open(candidate)
		if err != nil {
			if candidate == explicitDebug {
				s.Close()
				return nil, fmt.Errorf("open debug file: %w", err)
			}
			continue
		}
		if len(id) == 0 || !bytes.Equal(id, sshELFBuildID(debug)) || debug.Machine != file.Machine {
			debug.Close()
			if candidate == explicitDebug {
				s.Close()
				return nil, fmt.Errorf("debug_build_id_mismatch")
			}
			continue
		}
		s.files = append(s.files, debug)
		s.paths = append(s.paths, candidate)
	}
	return s, nil
}

// Close releases all ELF descriptors owned by a single resolution attempt.
func (s *sshELFSources) Close() {
	for _, file := range s.files {
		_ = file.Close()
	}
}
