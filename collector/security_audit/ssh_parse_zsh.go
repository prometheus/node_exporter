package securityaudit

import (
	"bytes"
	"encoding/binary"
	"strconv"
)

// sshZshDecoder reads the Fedora Zsh 5.9 Eprog format after the kernel has copied it.
type sshZshDecoder struct {
	words   []uint32
	strings []byte
	pos     int
	strBase int
	depth   int
	out     sshSyntaxWriter
}

// renderZshSnapshot decodes a bounded Eprog; unknown wordcodes never yield a partial event.
func renderZshSnapshot(data []byte) ([]byte, error) {
	if len(data) < 8 {
		return nil, errSSHParserSnapshot
	}
	n := binary.LittleEndian.Uint32(data)
	data = data[4:]
	if n < 4 || n%4 != 0 || n > uint32(len(data)) {
		return nil, errSSHParserSnapshot
	}
	d := sshZshDecoder{words: make([]uint32, n/4), strings: data[n:]}
	for i := range d.words {
		d.words[i] = binary.LittleEndian.Uint32(data[i*4:])
	}
	d.node()
	if d.pos != len(d.words)-1 || d.peek() != 0 {
		d.out.err = sshParseError("trailing Zsh wordcode")
	}
	return d.out.finish()
}

// peek reads the next wordcode without advancing outside the snapshot.
func (d *sshZshDecoder) peek() uint32 {
	if d.pos >= len(d.words) {
		d.out.err = sshParseError("unexpected end of Zsh wordcode")
		return 0
	}
	return d.words[d.pos]
}

// take consumes one wordcode.
func (d *sshZshDecoder) take() uint32 {
	v := d.peek()
	d.pos++
	return v
}

// word decodes either a short inline word or a reference into the current string table.
func (d *sshZshDecoder) word() string {
	code := d.take()
	if code == 6 || code == 7 {
		return ""
	}
	var src []byte
	if code&2 != 0 {
		inline := [4]byte{byte(code >> 3), byte(code >> 11), byte(code >> 19), 0}
		src = inline[:bytes.IndexByte(inline[:], 0)]
	} else {
		offset := uint64(d.strBase) + uint64(code>>2)
		if offset >= uint64(len(d.strings)) {
			d.out.err = sshParseError("Zsh string offset out of bounds")
			return ""
		}
		src = d.strings[offset:]
		end := bytes.IndexByte(src, 0)
		if end < 0 {
			d.out.err = sshParseError("unterminated Zsh string")
			return ""
		}
		src = src[:end]
	}
	out := make([]byte, 0, len(src))
	const tokens = "#$^*(())$=|{}[]`<>>?~`,-!'\"\\"
	for i := 0; i < len(src); i++ {
		c := src[i]
		switch {
		case c == 0x83:
			i++
			if i >= len(src) || src[i]^32 == 0 {
				d.out.err = sshParseError("invalid Zsh Meta encoding")
				return ""
			}
			out = append(out, src[i]^32)
		case code&1 != 0 && c >= 0x84 && int(c-0x84) < len(tokens):
			out = append(out, tokens[c-0x84])
		case code&1 != 0 && c == 0xa0:
			out = append(out, '\\')
		case code&1 != 0 && c == 0xa1:
			out = append(out, '\'', '\'')
		default:
			out = append(out, c)
		}
	}
	return string(out)
}

// wordList renders a bounded sequence of lexical words.
func (d *sshZshDecoder) wordList(n uint32) {
	if n > uint32(len(d.words)) {
		d.out.err = errSSHParserSnapshot
		return
	}
	for i := uint32(0); i < n && d.out.err == nil; i++ {
		if i > 0 {
			d.out.put(" ")
		}
		d.out.put(d.word())
	}
}

// end validates the skip offset of a compound wordcode before its child is decoded.
func (d *sshZshDecoder) end(skip uint32) int {
	end := uint64(d.pos) + uint64(skip)
	if end >= uint64(len(d.words)) {
		d.out.err = errSSHParserSnapshot
		return d.pos
	}
	return int(end)
}

// expectEnd rejects child decoders that fail to consume exactly their compound body.
func (d *sshZshDecoder) expectEnd(end int) {
	if d.pos != end && d.out.err == nil {
		d.out.err = sshParseError("Zsh compound length mismatch")
	}
}

// terminatedBody consumes the embedded END marker of a function, group, or subshell.
func (d *sshZshDecoder) terminatedBody(end int) {
	if d.peek() == 0 {
		d.out.put(":")
	} else {
		d.node()
	}
	if d.take() != 0 {
		d.out.err = sshParseError("missing Zsh body terminator")
	}
	d.expectEnd(end)
}

// node renders one Zsh wordcode subtree and keeps recursive depth bounded.
func (d *sshZshDecoder) node() {
	if d.out.err != nil {
		return
	}
	d.depth++
	if d.depth > 256 {
		d.out.err = errSSHParserSnapshot
		return
	}
	defer func() { d.depth-- }()
	code := d.take()
	data := code >> 5
	w := &d.out
	switch code & 31 {
	case 1: // list
		if data&32 != 0 {
			d.take()
		}
		d.node()
		if data&4 != 0 {
			w.put(" &")
			if data&8 != 0 {
				w.put("|")
			}
		}
		if data&16 == 0 {
			w.line()
			if d.peek()&31 != 1 {
				w.err = errSSHParserSnapshot
			}
			d.node()
		}
	case 2: // and/or sublist
		if data&8 != 0 {
			w.put("! ")
		}
		if data&4 != 0 {
			w.put("coproc ")
		}
		if data&16 != 0 {
			d.take()
		}
		d.node()
		if op := data & 3; op != 0 {
			if op > 2 || d.peek()&31 != 2 {
				w.err = errSSHParserSnapshot
				return
			}
			if op == 1 {
				w.put(" && ")
			} else {
				w.put(" || ")
			}
			d.node()
		}
	case 3: // pipeline
		if data&1 != 0 {
			d.take()
		}
		d.node()
		if data&1 != 0 {
			w.put(" | ")
			if d.peek()&31 != 3 {
				w.err = errSSHParserSnapshot
			}
			d.node()
		}
	case 4:
		d.redirections(data)
	case 5:
		d.assignment(data, false)
		d.node()
	case 6:
		d.wordList(data)
	case 7:
		d.wordList(data)
		n := d.take()
		for ; n != 0 && w.err == nil; n-- {
			c := d.take()
			if c&31 != 5 {
				w.err = errSSHParserSnapshot
				break
			}
			w.put(" ")
			d.assignment(c>>5, true)
		}
	case 8, 9:
		end := d.end(data)
		d.take() // reserved try/always word
		if code&31 == 8 {
			w.put("( ")
		} else {
			w.put("{ ")
		}
		d.terminatedBody(end)
		w.line()
		if code&31 == 8 {
			w.put(")")
		} else {
			w.put("}")
		}
	case 10:
		w.put("time")
		if data == 1 {
			w.put(" ")
			d.node()
		}
	case 11:
		end := d.end(data)
		n := d.take()
		if n == 0 {
			w.put("function")
		} else if n == 1 {
			w.put(d.word() + "()")
		} else {
			w.put("function ")
			d.wordList(n)
		}
		w.put(" { ")
		oldBase := d.strBase
		off := d.take()
		if uint64(oldBase)+uint64(off) > uint64(len(d.strings)) {
			w.err = errSSHParserSnapshot
			return
		}
		d.strBase += int(off)
		d.take()
		d.take()
		d.take()
		d.terminatedBody(end)
		d.strBase = oldBase
		w.line()
		w.put("}")
		if n == 0 && w.err == nil {
			end = d.end(d.peek())
			d.take()
			nargs := d.take()
			if nargs != 0 {
				w.put(" ")
				d.wordList(nargs)
			}
			d.expectEnd(end)
		}
	case 12, 13:
		kind := data & 3
		if code&31 == 13 {
			kind = data & 1
			w.put("select ")
		} else {
			w.put("for ")
		}
		if kind == 2 {
			w.put("((" + d.word() + "; " + d.word() + "; " + d.word() + "))")
		} else {
			w.put(d.word())
			if kind == 1 {
				w.put(" in ")
				d.wordList(d.take())
			}
		}
		w.line()
		w.put("do ")
		d.node()
		w.line()
		w.put("done")
	case 14:
		if data&1 != 0 {
			w.put("until ")
		} else {
			w.put("while ")
		}
		d.node()
		w.line()
		w.put("do ")
		d.node()
		w.line()
		w.put("done")
	case 15:
		w.put("repeat " + d.word())
		w.line()
		w.put("do ")
		d.node()
		w.line()
		w.put("done")
	case 16:
		d.caseList(data)
	case 17:
		d.conditionalList(data)
	case 18:
		d.pos--
		w.put("[[ ")
		d.test()
		w.put(" ]]")
	case 19:
		w.put("((" + d.word() + "))")
	case 21:
		end := d.end(data)
		try := d.take()
		if try&31 != 21 {
			w.err = errSSHParserSnapshot
			return
		}
		w.put("{ ")
		d.terminatedBody(d.end(try >> 5))
		w.line()
		w.put("} always { ")
		d.node()
		d.expectEnd(end)
		w.line()
		w.put("}")
	default:
		w.err = sshParseError("unknown Zsh wordcode " + strconv.FormatUint(uint64(code&31), 10))
	}
}

// caseList renders each pattern and its corresponding branch in the same command.
func (d *sshZshDecoder) caseList(data uint32) {
	end := d.end(data >> 3)
	if data&7 != 0 {
		d.out.err = errSSHParserSnapshot
		return
	}
	w := &d.out
	w.put("case " + d.word() + " in")
	for d.pos < end && w.err == nil {
		branch := d.take()
		kind := branch >> 5 & 7
		if branch&31 != 16 || kind < 1 || kind > 3 {
			w.err = errSSHParserSnapshot
			return
		}
		branchEnd := d.end(branch >> 8)
		n := d.take()
		if n == 0 || n > uint32(len(d.words)) || branchEnd > end {
			w.err = errSSHParserSnapshot
			return
		}
		w.line()
		w.put("(")
		for i := uint32(0); i < n && w.err == nil; i++ {
			if i > 0 {
				w.put(" | ")
			}
			w.put(d.word())
			d.take() // cached pattern index
		}
		w.put(") ")
		d.node()
		d.expectEnd(branchEnd)
		w.line()
		w.put([4]string{"", ";;", ";&", ";|"}[kind])
	}
	d.expectEnd(end)
	w.line()
	w.put("esac")
}

// conditionalList keeps all if/elif/else branches in the same top-level event.
func (d *sshZshDecoder) conditionalList(data uint32) {
	end := d.end(data >> 2)
	if data&3 != 0 {
		d.out.err = errSSHParserSnapshot
		return
	}
	seenElse := false
	for first := true; d.pos < end && d.out.err == nil; first = false {
		next := d.take()
		if next&31 != 17 || seenElse {
			d.out.err = errSSHParserSnapshot
			break
		}
		switch {
		case first && next>>5&3 == 1:
			d.out.put("if ")
		case !first && next>>5&3 == 2:
			d.out.put("elif ")
		case !first && next>>5&3 == 3:
			d.out.put("else ")
			seenElse = true
		default:
			d.out.err = errSSHParserSnapshot
		}
		if !seenElse {
			d.node()
			d.out.line()
			d.out.put("then ")
		}
		d.node()
		d.out.line()
	}
	d.expectEnd(end)
	d.out.put("fi")
}

// assignment renders Zsh scalar and array assignments, including +=.
func (d *sshZshDecoder) assignment(data uint32, typeset bool) {
	d.out.put(d.word())
	if data&2 != 0 && typeset {
		d.word()
		return
	}
	if data&2 != 0 {
		d.out.put("+")
	}
	d.out.put("=")
	if data&1 != 0 {
		d.out.put("(")
		d.wordList(data >> 2)
		d.out.put(")")
	} else {
		d.out.put(d.word())
	}
	if !typeset {
		d.out.put(" ")
	}
}

// test reconstructs the condition expression without expanding it.
func (d *sshZshDecoder) test() {
	if d.out.err != nil {
		return
	}
	d.depth++
	defer func() { d.depth-- }()
	code := d.take()
	if d.depth > 256 || code&31 != 18 {
		d.out.err = errSSHParserSnapshot
		return
	}
	switch kind := code >> 5 & 127; kind {
	case 0:
		d.out.put("! ")
		d.test()
	case 1, 2:
		d.out.put("( ")
		d.test()
		if kind == 1 {
			d.out.put(" && ")
		} else {
			d.out.put(" || ")
		}
		d.test()
		d.out.put(" )")
	default:
		ops := [...]string{"=", "==", "!=", "<", ">", "-nt", "-ot", "-ef", "-eq", "-ne", "-lt", "-gt", "-le", "-ge", "=~"}
		if kind >= 3 && kind < 3+uint32(len(ops)) {
			d.out.put(d.word() + " " + ops[kind-3] + " " + d.word())
			if kind == 3 || kind == 4 || kind == 5 {
				d.take() // cached pattern index
			}
		} else if kind >= 'A' && kind <= 'z' {
			d.out.put("-" + string(rune(kind)) + " " + d.word())
		} else {
			d.out.err = errSSHParserSnapshot
		}
	}
}

// redirections collect prefix-encoded redirects, then render them after the command body.
func (d *sshZshDecoder) redirections(first uint32) {
	type redir struct {
		kind, fd                       uint32
		word, raw, delimiter, variable string
	}
	var list []redir
	for data := first; d.out.err == nil; data = d.take() >> 5 {
		r := redir{kind: data & 31, fd: d.take(), word: d.word()}
		if data&64 != 0 {
			r.raw, r.delimiter = d.word(), d.word()
		}
		if data&32 != 0 {
			r.variable = d.word()
		}
		list = append(list, r)
		if d.peek()&31 != 4 {
			break
		}
	}
	d.node()
	ops := [...]string{">", ">|", ">>", ">>|", "&>", "&>|", "&>>", "&>>|", "<>", "<", "<<", "<<-", "<<<", "<&", ">&", ">&", "<", ">"}
	for _, r := range list {
		if r.kind >= uint32(len(ops)) {
			d.out.err = errSSHParserSnapshot
			return
		}
		d.out.put(" ")
		if r.variable != "" {
			d.out.put("{" + r.variable + "}")
		} else if r.kind < 4 || r.kind > 7 {
			d.out.put(strconv.FormatUint(uint64(r.fd), 10))
		}
		if r.raw != "" && r.kind == 12 {
			d.out.put("<<" + r.raw)
			d.out.addHere(r.word, r.delimiter)
		} else if r.kind == 15 {
			d.out.put(">&-")
		} else {
			d.out.put(ops[r.kind] + r.word)
		}
	}
}
