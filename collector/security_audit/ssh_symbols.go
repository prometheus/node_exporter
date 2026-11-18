package securityaudit

import (
	"bytes"
	"debug/elf"
	"encoding/hex"
	"fmt"
)

// sshELFBuildID reads the GNU build ID without relying on section names in external debug files.
func sshELFBuildID(file *elf.File) []byte {
	for _, section := range file.Sections {
		if section.Type != elf.SHT_NOTE {
			continue
		}
		data, err := section.Data()
		if err != nil {
			continue
		}
		for len(data) >= 12 {
			nameSize := int(file.ByteOrder.Uint32(data))
			descSize := int(file.ByteOrder.Uint32(data[4:]))
			kind := file.ByteOrder.Uint32(data[8:])
			nameEnd := 12 + nameSize
			descStart := 12 + (nameSize+3)&^3
			end := descStart + descSize
			next := descStart + (descSize+3)&^3
			if nameSize < 0 || descSize < 0 || nameEnd > len(data) || end > len(data) || next > len(data) {
				break
			}
			if kind == 3 && bytes.Equal(bytes.TrimRight(data[12:nameEnd], "\x00"), []byte("GNU")) {
				return append([]byte(nil), data[descStart:end]...)
			}
			data = data[next:]
		}
	}
	return nil
}

// sshSymbolOffsets resolves defined functions to executable-file offsets, including PIE/shared libraries.
func sshSymbolOffsets(path string, names []string) (map[string]uint64, error) {
	return sshSymbolOffsetsWithDebugPath(path, path, names)
}

// sshSymbolOffsetsWithDebugPath resolves a pinned inode while retaining its debug-file search directory.
func sshSymbolOffsetsWithDebugPath(path, debugPath string, names []string) (map[string]uint64, error) {
	bundle, err := openSSHELFSources(path, debugPath, "")
	if err != nil {
		return nil, err
	}
	defer bundle.Close()
	executable := bundle.executable
	sources := bundle.files
	buildID := sshELFBuildID(executable)
	wanted := make(map[string]bool)
	for _, name := range names {
		wanted[name] = true
	}
	result := make(map[string]uint64)
	for _, source := range sources {
		symbols, symbolErr := source.Symbols()
		if symbolErr != nil && symbolErr != elf.ErrNoSymbols {
			return nil, symbolErr
		}
		dynamic, dynamicErr := source.DynamicSymbols()
		if dynamicErr != nil && dynamicErr != elf.ErrNoSymbols {
			return nil, dynamicErr
		}
		for _, symbol := range append(symbols, dynamic...) {
			if !wanted[symbol.Name] || symbol.Section == elf.SHN_UNDEF || elf.ST_TYPE(symbol.Info) != elf.STT_FUNC {
				continue
			}
			if offset, err := sshELFCodeOffset(executable, symbol.Value); err == nil {
				result[symbol.Name] = offset
			}
		}
	}
	for _, name := range names {
		if _, ok := result[name]; !ok {
			return nil, fmt.Errorf("symbol_missing=%s build_id=%s local_debug_symbols_required=true", name, hex.EncodeToString(buildID))
		}
	}
	return result, nil
}
