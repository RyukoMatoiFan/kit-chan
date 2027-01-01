package main

import (
	"bytes"
	"encoding/binary"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

type textFormat struct {
	encoding                      string
	hasBOM, isCRLF, lowConfidence bool
}

const cpTable = "ЂЃ‚ѓ„…†‡€‰Љ‹ЊЌЋЏђ‘’“”•–—�™љ›њќћџ\u00a0ЎўЈ¤Ґ¦§Ё©Є«¬\u00ad®Ї°±Ііґµ¶·ё№є»јЅѕїАБВГДЕЖЗИЙКЛМНОПРСТУФХЦЧШЩЪЫЬЭЮЯабвгдежзийклмнопрстуфхцчшщъыьэюя"

var cpRunes = []rune(cpTable)
var cpBytes = func() map[rune]byte {
	m := map[rune]byte{}
	for i, r := range cpRunes {
		if r != utf8.RuneError {
			m[r] = byte(i + 128)
		}
	}
	return m
}()

func decodeText(raw []byte) (string, textFormat, error) {
	f := textFormat{encoding: "utf8"}
	var s string
	switch {
	case bytes.HasPrefix(raw, []byte("\uFEFF")):
		f.hasBOM = true
		s = string(raw[3:])
	case bytes.HasPrefix(raw, []byte{255, 254}), bytes.HasPrefix(raw, []byte{254, 255}):
		if len(raw)%2 != 0 {
			return "", f, errPolicyDenied
		}
		var order binary.ByteOrder = binary.LittleEndian
		f.encoding = "utf16le"
		f.hasBOM = true
		if raw[0] == 254 {
			order = binary.BigEndian
			f.encoding = "utf16be"
		}
		words := make([]uint16, len(raw)/2-1)
		for i := range words {
			words[i] = order.Uint16(raw[2+i*2:])
			if i > 0 && words[i-1] >= 0xd800 && words[i-1] <= 0xdbff {
				if words[i] < 0xdc00 || words[i] > 0xdfff {
					return "", f, errPolicyDenied
				}
			} else if words[i] >= 0xdc00 && words[i] <= 0xdfff {
				return "", f, errPolicyDenied
			}
		}
		if len(words) > 0 && words[len(words)-1] >= 0xd800 && words[len(words)-1] <= 0xdbff {
			return "", f, errPolicyDenied
		}
		s = string(utf16.Decode(words))
	case utf8.Valid(raw):
		s = string(raw)
	default:
		f.encoding = "cp1251"
		var b strings.Builder
		letters, pairs, punct := 0, 0, 0
		var prev rune
		for _, v := range raw {
			r := rune(v)
			if v >= 128 {
				r = cpRunes[v-128]
				if r == utf8.RuneError {
					return "", f, errPolicyDenied
				}
				if unicode.Is(unicode.Cyrillic, r) {
					letters++
					if prev != 0 && strings.Contains(" ст но то на ен ов ни ра во ко ро по пр ри ве ет те ос из ал ли ре та ан не от го ка ор ол ер да ел ла ин ти ый ва ит ед ил ес ат ", string([]rune{prev, unicode.ToLower(r)})) {
						pairs++
					}
				} else {
					punct++
				}
			}
			prev = unicode.ToLower(r)
			b.WriteRune(r)
		}
		if letters == 0 || punct > letters+2 {
			return "", f, errPolicyDenied
		}
		f.lowConfidence = letters < 4 || pairs*10 < letters
		s = b.String()
	}
	if !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
		return "", f, errPolicyDenied
	}
	controls := 0
	for _, r := range s {
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			controls++
		}
	}
	if controls*50 > utf8.RuneCountInString(s) {
		return "", f, errPolicyDenied
	}
	f.isCRLF = strings.Contains(s, "\r\n")
	return s, f, nil
}

func (f textFormat) encode(s string) ([]byte, error) {
	if !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
		return nil, errPolicyDenied
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if f.isCRLF {
		s = strings.ReplaceAll(s, "\n", "\r\n")
	}
	if f.hasBOM {
		s = "\uFEFF" + s
	}
	switch f.encoding {
	case "cp1251":
		out := make([]byte, 0, len(s))
		for _, r := range s {
			if r < 128 {
				out = append(out, byte(r))
				continue
			}
			v, ok := cpBytes[r]
			if !ok {
				return nil, errPolicyDenied
			}
			out = append(out, v)
		}
		return out, nil
	case "utf16le", "utf16be":
		var order binary.AppendByteOrder = binary.LittleEndian
		if f.encoding == "utf16be" {
			order = binary.BigEndian
		}
		var out []byte
		for _, v := range utf16.Encode([]rune(s)) {
			out = order.AppendUint16(out, v)
		}
		return out, nil
	}
	return []byte(s), nil
}
