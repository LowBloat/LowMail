// The subject prefixes are those of mail-parser
// (https://github.com/stalwartlabs/mail-parser).
//
// SPDX-FileCopyrightText: 2020 Stalwart Labs LLC <hello@stalw.art>
// SPDX-License-Identifier: Apache-2.0 OR MIT

package threads

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

// replyWords are the prefixes that make a subject a reply ("Re:", "AW:",
// "SV:", "RES:"...) for the fallback that groups by subject.
var replyWords = set("re", "aw", "sv", "vs", "res", "antw", "odp", "ynt", "rif", "atb", "回复", "答复")

// replyPrefixes and forwardPrefixes are what mail programs put before the
// subject of a reply or a forward, in many languages, lower-cased.
var replyPrefixes = set(
	"re", "res", "resp", "resposta", "respuesta", "rsp", "ref", "réf", "rép", "rep", "réponse", "reponse",
	"aw", "antw", "antwort", "antwoord", "sv", "svar", "svara", "vast", "vastaus", "vastus", "vá", "va",
	"válasz", "valasz", "r", "ri", "rif", "odp", "odpowiedź", "odpowiedz", "odpov", "odg", "odgovor",
	"απ", "σχετ", "απάντηση", "ynt", "yn", "yan", "yanıt", "yanit", "atb", "atb.", "atbilde", "ateb",
	"ats", "ats.", "atsakymas", "bls", "balas", "השב", "תשובה", "رد", "پاسخ", "отв", "ответ", "відп",
	"відповідь", "отг", "отговор", "回复", "回覆", "答复", "答覆", "返信", "회신", "답장", "ตอบกลับ", "பதில்",
	"trả lời",
)

var forwardPrefixes = set(
	"fwd", "fw", "rv", "reenviado", "enc", "encaminhado", "tr", "transfert", "wg", "weitergeleitet",
	"doorst", "doorgestuurd", "vs", "videresendt", "vb", "vidarebefordrat", "vl", "välitetty", "ed",
	"edastatud", "fs", "framsenda", "i", "inoltro", "inoltrato", "pd", "podaj dalej", "przekazane",
	"prosl", "proslijeđeno", "πρθ", "προωθ", "προωθημένο", "i\u0307lt", "ilt", "i\u0307let", "ilet",
	"i\u0307letilen", "iletilen", "yml", "ymlaen", "pārs", "pārs.", "pārsūtīts", "persiųsta", "trs",
	"terusan", "teruskan", "továbbítás", "הועבר", "העברה", "إعادة توجيه", "перес", "переслано",
	"пересылка", "пре", "препратено", "转发", "转寄", "轉寄", "転送", "전달", "ส่งต่อ", "முன்னனுப்பு",
	"chuyển tiếp",
)

const (
	// maxPrefix is the longest prefix, in bytes: a first word longer than
	// this starts the subject proper.
	maxPrefix = 40
	// maxUnknownPrefix is the length, in letters, up to which any word right
	// before a colon counts as a prefix in a language not listed above.
	maxUnknownPrefix = 4
)

func set(words ...string) map[string]bool {
	m := make(map[string]bool, len(words))
	for _, w := range words {
		m[w] = true
	}
	return m
}

// lower lower-cases s with the full Unicode rules: İ keeps its dot (Turkish
// prefixes) and a final Σ becomes ς.
func lower(s string) string { return cases.Lower(language.Und).String(s) }

// BaseSubject is the subject a conversation shares, for comparing and
// sorting: [ThreadName] in lower case.
func BaseSubject(subject string) string { return lower(ThreadName(subject)) }

// ThreadName is the subject without what replying, forwarding and mailing
// lists add to it: reply and forward prefixes in many languages with their
// counters (Re[2]:), list tags in brackets, "[Fwd: ...]" around the whole
// and "(fwd)" at the end. A subject made only of such parts gives "", and
// one that is just a tag keeps it.
func ThreadName(subject string) string {
	var (
		start, end int // the word being read; end is 0 until it ended
		inWord     bool
		name       int // where the subject proper starts

		inTag, skipTag bool // inside [...]; the tag is not a forward
		tagEnd         int  // after the last tag

		// A prefix whose colon is still to come: "Re[2]" before its ":".
		pending bool
		// "[Fwd: subject]": the forward was seen, and its subject.
		inForward          bool
		innerFrom, innerTo int
	)
	endWord := func(pos int) {
		if end == 0 {
			end = pos
		}
	}
scan:
	for pos, c := range subject {
		switch {
		case c == '[':
			if inTag {
				break scan
			}
			if inWord {
				endWord(pos)
				if !isPrefix(subject, start, end, pos) {
					break scan
				}
				pending = true
			}
			inWord, inTag = false, true
		case c == ']' && inTag:
			if inForward && inWord {
				innerFrom, innerTo = start, pos
			}
			if !pending {
				tagEnd = pos + 1
			}
			inTag, skipTag, inWord, inForward = false, false, false, false
		case c == ':' && !inTag:
			if pending == inWord {
				break scan
			}
			if inWord {
				endWord(pos)
				if !isPrefix(subject, start, end, pos) {
					break scan
				}
			}
			pending, inWord = false, false
			name = pos + 1
		case c == ':' && !skipTag:
			endWord(pos)
			switch word := lower(span(subject, start, end)); {
			case forwardPrefixes[word]:
				inWord, inForward = false, true
			case inForward && replyPrefixes[word]:
				inWord = false
			default:
				skipTag = true
			}
		case unicode.IsSpace(c):
			endWord(pos)
		case !inWord:
			start, end, inWord = pos, 0, true
		case !inTag && pos-start > maxPrefix:
			break scan
		}
	}
	if tagEnd > name || innerFrom > name && tagEnd > innerFrom {
		if s := trimForwarded(subject[tagEnd:]); s != "" {
			return s
		}
	}
	if innerFrom > name {
		if s := trimForwarded(subject[innerFrom:innerTo]); s != "" {
			return s
		}
	}
	return trimForwarded(subject[name:])
}

// span is s[from:to], or "" when the word it stands for never ended.
func span(s string, from, to int) string {
	if from >= to {
		return ""
	}
	return s[from:to]
}

// isPrefix reports whether the word s[start:end] before the separator (a
// colon, or the bracket of a counter) is a reply or forward prefix: a known
// one, any short word right before the separator that is not the scheme of
// an address, or a known one of several words ("podaj dalej").
func isPrefix(s string, start, end, separator int) bool {
	word := lower(span(s, start, end))
	if replyPrefixes[word] || forwardPrefixes[word] {
		return true
	}
	if end == separator {
		return !strings.HasPrefix(s[separator:], "://") && isShortWord(word)
	}
	words := strings.TrimRightFunc(span(s, start, separator), unicode.IsSpace)
	if len(words) > maxPrefix {
		return false
	}
	words = lower(words)
	return replyPrefixes[words] || forwardPrefixes[words]
}

func isShortWord(word string) bool {
	if word == "" || utf8.RuneCountInString(word) > maxUnknownPrefix {
		return false
	}
	for _, c := range word {
		if !unicode.In(c, unicode.L, unicode.Nl, unicode.Other_Alphabetic) {
			return false
		}
	}
	return true
}

// trimForwarded removes the space around s and the forward marks in
// parentheses at its end: "x (fwd) (fwd)".
func trimForwarded(s string) string {
	for {
		s = strings.TrimSpace(s)
		if !strings.HasSuffix(s, ")") {
			return s
		}
		open := strings.LastIndexAny(s[:len(s)-1], "()")
		if open < 0 || s[open] == ')' {
			return s
		}
		if mark := s[open+1 : len(s)-1]; len(mark) < 2 || !forwardPrefixes[lower(mark)] {
			return s
		}
		s = s[:open]
	}
}
