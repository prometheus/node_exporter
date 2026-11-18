package securityaudit

import (
	"debug/dwarf"
	"debug/elf"
	"encoding/binary"
	"fmt"
)

type sshDwarfParameter struct {
	file     *elf.File
	location any
	base     uint64
	addrBase uint64
	version  uint16
}

// sshDwarfVersion reads a compilation-unit header containing an entry, including DWARF64 units.
func sshDwarfVersion(file *elf.File, offset dwarf.Offset) uint16 {
	section := file.Section(".debug_info")
	if section == nil {
		return 0
	}
	data, err := section.Data()
	if err != nil {
		return 0
	}
	for start := uint64(0); start+6 <= uint64(len(data)); {
		size := uint64(binary.LittleEndian.Uint32(data[start:]))
		header := uint64(4)
		if size == 0xffffffff {
			if start+14 > uint64(len(data)) {
				return 0
			}
			size = binary.LittleEndian.Uint64(data[start+4:])
			header = 12
		}
		end := start + header + size
		if end <= start || end > uint64(len(data)) {
			return 0
		}
		if uint64(offset) >= start+header && uint64(offset) < end {
			return binary.LittleEndian.Uint16(data[start+header:])
		}
		start = end
	}
	return 0
}

// sshULEB reads a bounded unsigned LEB128 value from untrusted debug sections.
func sshULEB(data []byte, offset *int) (uint64, error) {
	var value uint64
	for shift := uint(0); shift < 64; shift += 7 {
		if *offset >= len(data) {
			return 0, fmt.Errorf("truncated LEB128")
		}
		b := data[*offset]
		*offset++
		if shift == 63 && b > 1 {
			return 0, fmt.Errorf("LEB128 overflow")
		}
		value |= uint64(b&127) << shift
		if b < 128 {
			return value, nil
		}
	}
	return 0, fmt.Errorf("LEB128 overflow")
}

// registerAt proves a parameter is held in one register at the exact parser call instruction.
func (p sshDwarfParameter) registerAt(pc uint64, register byte) bool {
	if expression, ok := p.location.([]byte); ok {
		return len(expression) == 1 && expression[0] == 0x50+register
	}
	offset, ok := p.location.(int64)
	if !ok || offset < 0 {
		return false
	}
	name := ".debug_loc"
	if p.version >= 5 {
		name = ".debug_loclists"
	}
	section := p.file.Section(name)
	if section == nil {
		return false
	}
	data, err := section.Data()
	if err != nil || offset >= int64(len(data)) {
		return false
	}
	if p.version >= 5 {
		return p.dwarf5RegisterAt(data, int(offset), pc, register)
	}
	base := p.base
	for cursor := int(offset); cursor+16 <= len(data); {
		start, end := binary.LittleEndian.Uint64(data[cursor:]), binary.LittleEndian.Uint64(data[cursor+8:])
		cursor += 16
		if start == 0 && end == 0 {
			return false
		}
		if start == ^uint64(0) {
			base = end
			continue
		}
		if cursor+2 > len(data) {
			return false
		}
		size := int(binary.LittleEndian.Uint16(data[cursor:]))
		cursor += 2
		if size > len(data)-cursor {
			return false
		}
		if pc >= base+start && pc < base+end {
			return size == 1 && data[cursor] == 0x50+register
		}
		cursor += size
	}
	return false
}

// dwarf5RegisterAt handles standard DWARF5 location-list ranges, rejecting unsupported encodings.
func (p sshDwarfParameter) dwarf5RegisterAt(data []byte, cursor int, pc uint64, register byte) bool {
	base := p.base
	readAddr := func() (uint64, error) {
		if cursor+8 > len(data) {
			return 0, fmt.Errorf("truncated address")
		}
		value := binary.LittleEndian.Uint64(data[cursor:])
		cursor += 8
		return value, nil
	}
	indexedAddr := func() (uint64, error) {
		index, err := sshULEB(data, &cursor)
		if err != nil {
			return 0, err
		}
		section := p.file.Section(".debug_addr")
		if section == nil {
			return 0, fmt.Errorf("missing debug_addr")
		}
		addresses, err := section.Data()
		if err != nil {
			return 0, err
		}
		if index > (^uint64(0)-p.addrBase)/8 {
			return 0, fmt.Errorf("address index overflow")
		}
		offset := p.addrBase + index*8
		if offset > uint64(len(addresses)) || uint64(len(addresses))-offset < 8 {
			return 0, fmt.Errorf("invalid address index")
		}
		return binary.LittleEndian.Uint64(addresses[offset:]), nil
	}
	for cursor < len(data) {
		kind := data[cursor]
		cursor++
		var start, end uint64
		var err error
		switch kind {
		case 0:
			return false
		case 1:
			base, err = indexedAddr()
			if err != nil {
				return false
			}
			continue
		case 6:
			base, err = readAddr()
			if err != nil {
				return false
			}
			continue
		case 2:
			start, err = indexedAddr()
			if err == nil {
				end, err = indexedAddr()
			}
		case 3:
			start, err = indexedAddr()
			if err == nil {
				var length uint64
				length, err = sshULEB(data, &cursor)
				end = start + length
			}
		case 4:
			start, err = sshULEB(data, &cursor)
			if err == nil {
				end, err = sshULEB(data, &cursor)
			}
			start += base
			end += base
		case 7:
			start, err = readAddr()
			if err == nil {
				end, err = readAddr()
			}
		case 8:
			start, err = readAddr()
			if err == nil {
				var length uint64
				length, err = sshULEB(data, &cursor)
				end = start + length
			}
		case 5:
			start, end = 0, ^uint64(0)
		default:
			return false
		}
		if err != nil {
			return false
		}
		size, err := sshULEB(data, &cursor)
		if err != nil || size > uint64(len(data)-cursor) {
			return false
		}
		if pc >= start && pc < end {
			return size == 1 && data[cursor] == 0x50+register
		}
		cursor += int(size)
	}
	return false
}
