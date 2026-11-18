package securityaudit

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const sshBashNodeLimit = 256

const (
	bashCommand = iota + 1
	bashWords
	bashWord
	bashRedirect
	bashText
	bashCase
	bashCondition
	bashContinuation
)

var errSSHParserSnapshot = errors.New("invalid or unsupported SSH parser snapshot")

type sshBashNode struct {
	kind         byte
	value, extra uint32
	size         uint32
	text         string
	child        [6]*sshBashNode
}

// decodeBashSnapshot links the ordered kernel records without dereferencing process addresses.
func decodeBashSnapshot(data []byte) (*sshBashNode, error) {
	var nodes [sshBashNodeLimit + 1]*sshBashNode
	for id := 1; len(data) != 0; id++ {
		if id > sshBashNodeLimit || len(data) < 16 {
			return nil, errSSHParserSnapshot
		}
		parent := int(binary.LittleEndian.Uint16(data))
		slot, kind := data[2], data[3]
		n := &sshBashNode{kind: kind, value: binary.LittleEndian.Uint32(data[4:]),
			extra: binary.LittleEndian.Uint32(data[8:]), size: binary.LittleEndian.Uint32(data[12:])}
		data = data[16:]
		if kind < bashCommand || kind > bashContinuation {
			return nil, errSSHParserSnapshot
		}
		if kind == bashWord || kind == bashText || kind == bashContinuation {
			if n.size > uint32(len(data)) || bytes.IndexByte(data[:n.size], 0) >= 0 {
				return nil, errSSHParserSnapshot
			}
			n.text = string(data[:n.size])
			data = data[n.size:]
		}
		if id == 1 {
			if parent != 0 || slot != 0 || kind != bashCommand {
				return nil, errSSHParserSnapshot
			}
		} else {
			if parent <= 0 || parent >= id || slot == 0 || slot >= 6 || nodes[parent].child[slot] != nil {
				return nil, errSSHParserSnapshot
			}
			nodes[parent].child[slot] = n
		}
		nodes[id] = n
	}
	if nodes[1] == nil {
		return nil, errSSHParserSnapshot
	}
	return nodes[1], nil
}

// sshSyntaxWriter tracks a bounded output and emits here-document bodies at grammatical line breaks.
type sshSyntaxWriter struct {
	strings.Builder
	here []string
	err  error
}

// put appends only while the rendered text fits the event size limit.
func (w *sshSyntaxWriter) put(text string) {
	if w.err == nil {
		if len(text) > sshCommandMaxBytes-w.Len() {
			w.err = errSSHParserSnapshot
			return
		}
		w.WriteString(text)
	}
}

// line flushes pending here-documents at a syntactically significant newline.
func (w *sshSyntaxWriter) line() {
	w.put("\n")
	for _, h := range w.here {
		w.put(h)
	}
	w.here = nil
}

// addHere queues one body and its validated terminator.
func (w *sshSyntaxWriter) addHere(body, delimiter string) {
	if delimiter == "" || strings.ContainsAny(delimiter, "\r\n\x00") {
		w.err = errSSHParserSnapshot
		return
	}
	if body != "" && !strings.HasSuffix(body, "\n") {
		body += "\n"
	}
	w.here = append(w.here, body+delimiter+"\n")
}

// finish returns the complete text or rejects a failed reconstruction.
func (w *sshSyntaxWriter) finish() ([]byte, error) {
	if len(w.here) != 0 {
		w.line()
	}
	if w.err != nil || w.Len() == 0 {
		return nil, errSSHParserSnapshot
	}
	return []byte(w.String()), nil
}

// shellSingleQuote renders a literal delimiter without changing its contents.
func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

// renderBashSnapshot renders the parser tree, retaining lexical quoting and compound boundaries.
func renderBashSnapshot(data []byte) ([]byte, error) {
	root, err := decodeBashSnapshot(data)
	if err != nil {
		return nil, err
	}
	var w sshSyntaxWriter
	w.bashCommand(root)
	return w.finish()
}

// bashText reassembles a lexical word or raw text without evaluating it.
func (w *sshSyntaxWriter) bashText(n *sshBashNode, kind byte) string {
	var out strings.Builder
	for n != nil && n.kind == kind && !strings.ContainsAny(n.text, "\x01\x7f") {
		out.WriteString(n.text)
		n = n.child[1]
		if n == nil {
			return out.String()
		}
		kind = bashContinuation
	}
	w.err = errSSHParserSnapshot
	return ""
}

// bashWords walks the copied word list in parser order.
func (w *sshSyntaxWriter) bashWords(n *sshBashNode, join string) {
	for first := true; n != nil && w.err == nil; n = n.child[2] {
		if n.kind != bashWords {
			w.err = errSSHParserSnapshot
			return
		}
		if !first {
			w.put(join)
		}
		w.put(w.bashText(n.child[1], bashWord))
		first = false
	}
}

// bashCommand renders a typed Bash command and its attached redirects.
func (w *sshSyntaxWriter) bashCommand(n *sshBashNode) {
	if n == nil || n.kind != bashCommand {
		w.err = errSSHParserSnapshot
		return
	}
	c := n.child
	if n.extra&0x80 != 0 {
		w.put("time ")
		if n.extra&0x100 != 0 {
			w.put("-p ")
		}
	}
	if n.extra&4 != 0 {
		w.put("! ")
	}
	switch n.value {
	case 0, 5:
		if n.value == 0 {
			w.put("for ")
		} else {
			w.put("select ")
		}
		w.put(w.bashText(c[1], bashWord))
		w.put(" in ")
		w.bashWords(c[2], " ")
		w.line()
		w.put("do ")
		w.bashCommand(c[3])
		w.line()
		w.put("done")
	case 1:
		w.put("case " + w.bashText(c[1], bashWord) + " in")
		for clause := c[2]; clause != nil && w.err == nil; clause = clause.child[3] {
			if clause.kind != bashCase || clause.value > 2 || clause.child[1] == nil {
				w.err = errSSHParserSnapshot
				return
			}
			w.line()
			w.bashWords(clause.child[1], "|")
			w.put(") ")
			if clause.child[2] != nil {
				w.bashCommand(clause.child[2])
				w.line()
			}
			w.put([]string{";;", ";&", ";;&"}[clause.value])
		}
		w.line()
		w.put("esac")
	case 2, 8:
		if n.value == 2 {
			w.put("while ")
		} else {
			w.put("until ")
		}
		w.bashCommand(c[1])
		w.line()
		w.put("do ")
		w.bashCommand(c[2])
		w.line()
		w.put("done")
	case 3:
		w.put("if ")
		w.bashCommand(c[1])
		w.line()
		w.put("then ")
		w.bashCommand(c[2])
		w.line()
		if c[3] != nil {
			w.put("else ")
			w.bashCommand(c[3])
			w.line()
		}
		w.put("fi")
	case 4:
		w.bashWords(c[1], " ")
		w.bashRedirections(c[2])
		if c[1] == nil && c[2] == nil && c[5] == nil {
			w.err = errSSHParserSnapshot
		}
	case 6:
		w.bashCommand(c[1])
		switch n.extra >> 16 {
		case ';', '\n':
			w.line()
		case '&':
			w.put(" &")
			if c[2] != nil {
				w.line()
			}
		case '|', 288, 289:
			op := map[uint32]string{'|': " | ", 288: " && ", 289: " || "}[n.extra>>16]
			w.put(op)
			if c[2] == nil {
				w.err = errSSHParserSnapshot
			}
		default:
			w.err = errSSHParserSnapshot
		}
		if c[2] != nil {
			w.bashCommand(c[2])
		}
	case 7:
		w.put(w.bashText(c[1], bashWord) + "() ")
		w.bashCommand(c[2])
	case 9, 13:
		if n.value == 9 {
			w.put("{ ")
		} else {
			w.put("( ")
		}
		w.bashCommand(c[1])
		w.line()
		if n.value == 9 {
			w.put("}")
		} else {
			w.put(")")
		}
	case 10:
		w.put("((")
		w.bashWords(c[1], " ")
		w.put("))")
	case 11:
		w.put("[[ ")
		w.bashCond(c[1])
		w.put(" ]]")
	case 12:
		w.put("for ((")
		for i := 1; i <= 3; i++ {
			if i > 1 {
				w.put("; ")
			}
			w.bashWords(c[i], " ")
		}
		w.put("))")
		w.line()
		w.put("do ")
		w.bashCommand(c[4])
		w.line()
		w.put("done")
	case 14:
		w.put("coproc " + w.bashText(c[1], bashText) + " ")
		w.bashCommand(c[2])
	default:
		w.err = errSSHParserSnapshot
	}
	w.bashRedirections(c[5])
}

// bashCond renders a Bash conditional expression.
func (w *sshSyntaxWriter) bashCond(n *sshBashNode) {
	if n == nil || n.kind != bashCondition {
		w.err = errSSHParserSnapshot
		return
	}
	if n.extra&4 != 0 {
		w.put("! ")
	}
	switch n.value {
	case 1, 2:
		w.put("( ")
		w.bashCond(n.child[2])
		if n.value == 1 {
			w.put(" && ")
		} else {
			w.put(" || ")
		}
		w.bashCond(n.child[3])
		w.put(" )")
	case 3:
		w.put(w.bashText(n.child[1], bashWord) + " ")
		w.bashCond(n.child[2])
	case 4:
		w.bashCond(n.child[2])
		w.put(" " + w.bashText(n.child[1], bashWord) + " ")
		w.bashCond(n.child[3])
	case 5:
		w.put(w.bashText(n.child[1], bashWord))
	case 6:
		w.put("( ")
		w.bashCond(n.child[2])
		w.put(" )")
	default:
		w.err = errSSHParserSnapshot
	}
}

// bashRedirections renders the parser redirections and defers here-document bodies.
func (w *sshSyntaxWriter) bashRedirections(n *sshBashNode) {
	ops := [...]string{">", "<", "<", ">>", "<<", "<<<", "<&", ">&", "<<-", ">&", "&>", "<>", ">|", "<&", ">&", "<&", ">&", "<&", ">&", "&>>"}
	for ; n != nil && w.err == nil; n = n.child[4] {
		if n.kind != bashRedirect || n.value >= uint32(len(ops)) {
			w.err = errSSHParserSnapshot
			return
		}
		w.put(" ")
		if n.extra == ^uint32(0) {
			w.put("{" + w.bashText(n.child[3], bashWord) + "}")
		} else if n.value != 10 && n.value != 19 {
			w.put(strconv.FormatUint(uint64(n.extra), 10))
		}
		w.put(ops[n.value])
		switch n.value {
		case 4, 8:
			delimiter := w.bashText(n.child[2], bashText)
			body := w.bashText(n.child[1], bashWord)
			if w.err != nil {
				return
			}
			if n.child[1].value&2 != 0 {
				w.put(shellSingleQuote(delimiter))
			} else if strings.ContainsAny(delimiter, " \t'\x22\\;$|&()<>") {
				w.err = errSSHParserSnapshot
			} else {
				w.put(delimiter)
			}
			w.addHere(body, delimiter)
		case 6, 7, 15, 16:
			w.put(strconv.FormatUint(uint64(n.size), 10))
			if n.value >= 15 {
				w.put("-")
			}
		case 9:
			w.put("-")
		default:
			w.put(w.bashText(n.child[1], bashWord))
			if n.value == 17 || n.value == 18 {
				w.put("-")
			}
		}
	}
}

// sshParseError annotates a renderer error without including command text.
func sshParseError(detail string) error {
	return fmt.Errorf("%w: %s", errSSHParserSnapshot, detail)
}
