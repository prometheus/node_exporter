package securityaudit

import (
	"encoding/binary"
	"strings"
	"testing"
)

// TestZshFunctionSnapshot preserves the embedded body terminator and keeps the definition in one event.
func TestZshFunctionSnapshot(t *testing.T) {
	inline := func(s string) uint32 {
		out := uint32(2)
		for i := range s {
			out |= uint32(s[i]) << (3 + 8*i)
		}
		return out
	}
	words := []uint32{11 | 9<<5, 1, inline("f"), 0, 0, 0, 0, 6 | 1<<5, inline("pwd"), 0, 0}
	data := make([]byte, 4+4*len(words))
	binary.LittleEndian.PutUint32(data, uint32(4*len(words)))
	for i, word := range words {
		binary.LittleEndian.PutUint32(data[4+i*4:], word)
	}
	got, err := renderZshSnapshot(data)
	if err != nil || string(got) != "f() { pwd\n}" {
		t.Fatalf("rendered %q, %v", got, err)
	}

	binary.LittleEndian.PutUint32(data[len(data)-8:], 1)
	if got, err := renderZshSnapshot(data); err == nil || len(got) != 0 {
		t.Fatalf("invalid function emitted %q (%v)", got, err)
	}
}

// TestSSHParserRenderFailureDropsWholeSnapshot verifies that decoder failure has a separate counter.
func TestSSHParserRenderFailureDropsWholeSnapshot(t *testing.T) {
	c := sshCommandFixture("valid", 2)
	binary.LittleEndian.PutUint32(c.data[4:], 31)
	p := sshProcessorFixture()
	if got := p.add(c); len(got) != 0 || p.parseRenderFailure != 1 || p.parseTransportLoss != 0 {
		t.Fatalf("unknown opcode produced an event or wrong counters: %v", got)
	}
}

// TestBashSnapshotTextContinuation checks a word reconstructed across typed snapshot parts.
func TestBashSnapshotTextContinuation(t *testing.T) {
	prefix := strings.Repeat("x", 4095-17)
	ast := bashFixtureSnapshot(prefix)
	var part [16]byte
	binary.LittleEndian.PutUint16(part[:], 3)
	part[2], part[3] = 1, bashContinuation
	binary.LittleEndian.PutUint32(part[12:], 4)
	ast = append(append(ast, part[:]...), "tail"...)
	got, err := renderBashSnapshot(ast)
	if err != nil || string(got) != prefix+"tail" {
		t.Fatalf("long word length = %d, %v", len(got), err)
	}
}
