package gitrepo

import (
	"bufio"
	"bytes"
	"errors"
	"io"
)

// configParser reads a config file's bytes as git's config.c does, in git_parse_source, get_base_var, get_value and parse_value: a comment runs to the end of its line, a backslash before a newline continues only a value, and a value ends at its first NUL for whatever reads it.
type configParser struct {
	r *bufio.Reader
	// eof is set once the input ends, after which every character reads as a newline, as git reads it; last is the character read last.
	eof  bool
	last byte
	// err is a read that failed partway.
	err error
	// section and sub are the section the last header opened, its name lowercased and its subsection as written; name and value are the key being read.
	section, sub, name, value []byte
	hasSub                    bool
	// bad is set at the first line git rejects, where git stops and fails; tooLong once a name or kept value grows past maxConfigLineBytes.
	bad, tooLong bool
}

// errConfigTooLong is a config file, or a name or value in one, longer than a scan reads.
var errConfigTooLong = errors.New("longer than piko reads")

// maxConfigLineBytes caps a section, key or kept value a scan reads.
const maxConfigLineBytes = 1 << 20

// next is git's get_next_char: CRLF reads as a newline, and the end of the input as a newline too.
func (p *configParser) next() byte {
	c, err := p.r.ReadByte()
	if err != nil {
		if !errors.Is(err, io.EOF) && p.err == nil {
			p.err = err
		}
		p.eof, p.last = true, '\n'
		return '\n'
	}
	if c == '\r' {
		if d, err := p.r.ReadByte(); err == nil {
			if d == '\n' {
				p.last = '\n'
				return '\n'
			}
			_ = p.r.UnreadByte()
		}
	}
	p.last = c
	return c
}

// skipLine reads through the next newline, as git passes over a comment.
func (p *configParser) skipLine() {
	for {
		_, err := p.r.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil && !errors.Is(err, io.EOF) && p.err == nil {
			p.err = err
		}
		p.last = '\n'
		return
	}
}

// reject takes a line git rejects: git stops there and fails, so what follows is read from the next line on, which sets out at least what git would.
func (p *configParser) reject() {
	p.bad = true
	if p.last != '\n' {
		p.skipLine()
	}
}

// read calls found with each setting in section, or in every section when section is "".
func (p *configParser) read(section string, found func(ConfigSetting)) {
	// bom counts the bytes of a UTF-8 byte order mark read at the start, which git skips; -1 once past it.
	const utf8BOM = "\xef\xbb\xbf"
	bom := 0
	for {
		c := p.next()
		if bom >= 0 {
			switch {
			case c == utf8BOM[bom]:
				if bom++; bom == len(utf8BOM) {
					bom = -1
				}
				continue
			case bom > 0:
				// git takes no part of one.
				bom = -1
				p.reject()
				continue
			}
			bom = -1
		}
		switch {
		case p.tooLong:
			return
		case c == '\n':
			if p.eof {
				return
			}
		case isConfigSpace(c):
		case c == '#' || c == ';':
			p.skipLine()
		case c == '[':
			if !p.header() {
				p.reject()
			}
		case !isConfigAlpha(c) || !p.entry(c, section, found):
			p.reject()
		}
	}
}

// header reads a section header after its [, as get_base_var and get_extended_base_var do: [name], with letters, digits, - and ., or [name "subsection"].
func (p *configParser) header() bool {
	p.section, p.sub, p.hasSub = p.section[:0], p.sub[:0], false
	for {
		c := p.next()
		switch {
		case p.eof:
			return false
		case c == ']':
			return len(p.section) > 0
		case isConfigSpace(c):
			return p.subsection(c)
		case !isConfigKeyChar(c) && c != '.':
			return false
		}
		if p.section = append(p.section, toLowerASCII(c)); len(p.section) > maxConfigLineBytes {
			p.tooLong = true
			return false
		}
	}
}

// subsection reads the quoted subsection of a header, after the space that ends its name.
func (p *configParser) subsection(c byte) bool {
	for {
		if c == '\n' {
			return false
		}
		if c = p.next(); !isConfigSpace(c) {
			break
		}
	}
	if c != '"' {
		return false
	}
	p.hasSub = true
	for {
		c := p.next()
		switch c {
		case '\n':
			return false
		case '"':
			return p.next() == ']'
		case '\\':
			if c = p.next(); c == '\n' {
				return false
			}
		}
		if p.sub = append(p.sub, c); len(p.sub) > maxConfigLineBytes {
			p.tooLong = true
			return false
		}
	}
}

// entry reads a key whose name starts with c, and its value, as get_value does, and calls found with it when it is in section.
func (p *configParser) entry(c byte, section string, found func(ConfigSetting)) bool {
	p.name = append(p.name[:0], toLowerASCII(c))
	for {
		if c = p.next(); p.eof || !isConfigKeyChar(c) {
			break
		}
		if p.name = append(p.name, toLowerASCII(c)); len(p.name) > maxConfigLineBytes {
			p.tooLong = true
			return false
		}
	}
	for c == ' ' || c == '\t' {
		c = p.next()
	}
	keep := section == "" || string(p.section) == section
	p.value = p.value[:0]
	if c != '\n' && (c != '=' || !p.parseValue(keep)) {
		return false
	}
	if keep {
		value := p.value
		// git hands the value on as a C string.
		if i := bytes.IndexByte(value, 0); i >= 0 {
			value = value[:i]
		}
		found(ConfigSetting{Section: string(p.section), Subsection: string(p.sub), HasSubsection: p.hasSub, Name: string(p.name), Value: string(value)})
	}
	return true
}

// parseValue reads a value after its =, as parse_value does; one not kept is read but not stored.
func (p *configParser) parseValue(keep bool) bool {
	quote := false
	// trim is where trailing space starts, 0 when there is none.
	trim := 0
	end := func() bool {
		if trim > 0 {
			p.value = p.value[:trim]
		}
		return true
	}
	for {
		c := p.next()
		switch {
		case c == '\n':
			return !quote && end()
		case isConfigSpace(c) && !quote:
			if trim == 0 {
				trim = len(p.value)
			}
			if keep && len(p.value) > 0 {
				p.value = append(p.value, c)
			}
			continue
		case !quote && (c == ';' || c == '#'):
			// A comment runs to the end of the line, a backslash before the newline included.
			p.skipLine()
			return end()
		}
		trim = 0
		switch c {
		case '\\':
			switch c = p.next(); c {
			case '\n':
				continue
			case 't':
				c = '\t'
			case 'b':
				c = '\b'
			case 'n':
				c = '\n'
			case '\\', '"':
			default:
				return false
			}
		case '"':
			quote = !quote
			continue
		}
		if keep {
			if p.value = append(p.value, c); len(p.value) > maxConfigLineBytes {
				p.tooLong = true
				return false
			}
		}
	}
}

// isConfigSpace is git's isspace, which takes no vertical tab or form feed.
func isConfigSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}

func isConfigAlpha(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}

func isConfigKeyChar(c byte) bool {
	return isConfigAlpha(c) || '0' <= c && c <= '9' || c == '-'
}

func toLowerASCII(c byte) byte {
	if 'A' <= c && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}
