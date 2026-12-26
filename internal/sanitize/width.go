// The widths follow unicode-width
// (https://github.com/unicode-rs/unicode-width).
//
// SPDX-FileCopyrightText: 2015 The Rust Project Developers
// SPDX-License-Identifier: Apache-2.0 OR MIT

package sanitize

import (
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/width"
)

// runeWidth is how many columns a character takes where all letters are
// equally wide. ok is false for control characters, which take no place.
func runeWidth(r rune) (columns int, ok bool) {
	switch {
	case r < ' ' || r >= 0x7f && r < 0xa0:
		return 0, false
	case r < 0x300:
		if r == '\u00ad' {
			return 0, true
		}
		return 1, true
	case r == '\u115f':
		return 2, true
	case r == '\u2d7f':
		return 1, true
	case unicode.In(r, unicode.Mn, unicode.Me, unicode.Other_Grapheme_Extend, unicode.Other_Default_Ignorable_Code_Point, noWidth),
		unicode.Is(unicode.Cf, r) && !unicode.In(r, unicode.Prepended_Concatenation_Mark, visibleFormat):
		return 0, true
	}
	switch width.LookupRune(r).Kind() {
	case width.EastAsianWide, width.EastAsianFullwidth:
		return 2, true
	}
	return 1, true
}

// noWidth are vowels and marks that join the letter beside them, although
// Unicode does not list them with the ones that do.
var noWidth = &unicode.RangeTable{
	R16: []unicode.Range16{
		{Lo: 0x0605, Hi: 0x0605, Stride: 1},
		{Lo: 0x070f, Hi: 0x070f, Stride: 1},
		{Lo: 0x0890, Hi: 0x0891, Stride: 1},
		{Lo: 0x08e2, Hi: 0x08e2, Stride: 1},
		{Lo: 0x0d4e, Hi: 0x0d4e, Stride: 1},
		{Lo: 0x1160, Hi: 0x11ff, Stride: 1},
		{Lo: 0xa8fa, Hi: 0xa8fa, Stride: 1},
		{Lo: 0xd7b0, Hi: 0xd7c6, Stride: 1},
		{Lo: 0xd7cb, Hi: 0xd7fb, Stride: 1},
	},
	R32: []unicode.Range32{
		{Lo: 0x111c2, Hi: 0x111c3, Stride: 1},
		{Lo: 0x113d1, Hi: 0x113d1, Stride: 1},
		{Lo: 0x1193f, Hi: 0x1193f, Stride: 1},
		{Lo: 0x11941, Hi: 0x11941, Stride: 1},
		{Lo: 0x11a84, Hi: 0x11a89, Stride: 1},
		{Lo: 0x11d46, Hi: 0x11d46, Stride: 1},
		{Lo: 0x11f02, Hi: 0x11f02, Stride: 1},
	},
}

// visibleFormat are format characters with a shape of their own.
var visibleFormat = &unicode.RangeTable{
	R16: []unicode.Range16{{Lo: 0xfff9, Hi: 0xfffb, Stride: 1}},
	R32: []unicode.Range32{{Lo: 0x13430, Hi: 0x1343f, Stride: 1}},
}

// textColumns is how many columns a text takes. Emoji made of several
// characters are one, and so are lam and alef in Arabic.
func textColumns(s string) int {
	total := 0
	var previous rune
	var (
		lam    bool // a lam, and only marks since
		emoji  bool // the last thing was an emoji two columns wide
		joined bool // it goes on: what comes next is drawn into it
	)
	for i, r := range s {
		if r < 0x300 && (i+1 == len(s) || s[i+1] < utf8.RuneSelf) {
			total++
			previous, lam, emoji, joined = r, false, false, false
			continue
		}
		columns, _ := runeWidth(r)
		switch {
		case r == '\ufe0f':
			if one, _ := runeWidth(previous); one == 1 && mayBeEmoji(previous) {
				// A symbol of one column, shown as an emoji.
				if columns = 1; joined {
					columns = -1
				}
				emoji, joined = true, false
			}
		case r == '\u200d':
			joined = emoji
			continue
		case r >= 0x1f3fb && r <= 0x1f3ff && emoji:
			columns = 0
		case r >= 0x1f3fb && r <= 0x1f3ff && mayBeEmoji(previous):
			columns, emoji = 1, true
		case columns == 2:
			if joined {
				columns = 0
			}
			emoji, joined = mayBeEmoji(r), false
		case columns == 1:
			emoji = false
			if lam && isAlef(r) {
				columns = 0
			}
			lam = isLam(r)
		}
		total += columns
		previous = r
	}
	return total
}

// mayBeEmoji: the symbols that have an emoji of the same meaning.
func mayBeEmoji(r rune) bool {
	switch {
	case r >= '0' && r <= '9', r == '#', r == '*', r == '©', r == '®', r == '‼', r == '⁉', r == '™', r == 'ℹ', r == 'Ⓜ',
		r >= 0x2194 && r <= 0x21aa, r >= 0x231a && r <= 0x23fa, r >= 0x25aa && r <= 0x25fe, r >= 0x2600 && r <= 0x27bf,
		r == 0x2934, r == 0x2935, r >= 0x2b05 && r <= 0x2b55, r == 0x3030, r == 0x303d, r == 0x3297, r == 0x3299,
		r >= 0x1f000 && r <= 0x1faff:
		return true
	}
	return false
}

func isLam(r rune) bool {
	return r == 0x644 || r >= 0x6b5 && r <= 0x6b8 || r == 0x76a || r == 0x8a6 || r == 0x8c7
}

func isAlef(r rune) bool {
	switch r {
	case 0x622, 0x623, 0x625, 0x627, 0x671, 0x672, 0x673, 0x675, 0x773, 0x774:
		return true
	}
	return false
}
