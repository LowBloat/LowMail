package mailparse

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// replyPrefixes and forwardPrefixes are what mail programs put before the
// subject of a reply or a forward, in lower case.
var replyPrefixes = wordSet(
	"re", "res", "resp", "resposta", "respuesta", "rsp", "ref", "réf", "rép", "rep", "réponse", "reponse", "aw",
	"antw", "antwort", "antwoord", "sv", "svar", "svara", "vast", "vastaus", "vastus", "vá", "va", "válasz",
	"valasz", "r", "ri", "rif", "odp", "odpowiedź", "odpowiedz", "odpov", "odg", "odgovor", "απ", "σχετ",
	"απάντηση", "ynt", "yn", "yan", "yanıt", "yanit", "atb", "atb.", "atbilde", "ateb", "ats", "ats.",
	"atsakymas", "bls", "balas", "השב", "תשובה", "رد", "پاسخ", "отв", "ответ", "відп", "відповідь", "отг",
	"отговор", "回复", "回覆", "答复", "答覆", "返信", "회신", "답장", "ตอบกลับ", "பதில்", "trả lời",
)

var forwardPrefixes = wordSet(
	"fwd", "fw", "rv", "reenviado", "enc", "encaminhado", "tr", "transfert", "wg", "weitergeleitet", "doorst",
	"doorgestuurd", "vs", "videresendt", "vb", "vidarebefordrat", "vl", "välitetty", "ed", "edastatud", "fs",
	"framsenda", "i", "inoltro", "inoltrato", "pd", "podaj dalej", "przekazane", "prosl", "proslijeđeno", "πρθ",
	"προωθ", "προωθημένο", "i\u0307lt", "ilt", "i\u0307let", "ilet", "i\u0307letilen", "iletilen", "yml",
	"ymlaen", "pārs", "pārs.", "pārsūtīts", "persiųsta", "trs", "terusan", "teruskan", "továbbítás", "הועבר",
	"העברה", "إعادة توجيه", "перес", "переслано", "пересылка", "пре", "препратено", "转发", "转寄", "轉寄", "転送", "전달",
	"ส่งต่อ", "முன்னனுப்பு", "chuyển tiếp",
)

const (
	// maxPrefix is the longest prefix, in bytes.
	maxPrefix = 40
	// maxUnknownPrefix is how many letters a word before a colon may have to
	// be taken for a prefix in a language that is not in the lists.
	maxUnknownPrefix = 4
)

func wordSet(words ...string) map[string]bool {
	set := make(map[string]bool, len(words))
	for _, w := range words {
		set[w] = true
	}
	return set
}

// ThreadName is the subject without what replies, forwards and mailing lists
// add to it ("Re: Fwd: [list] Lunch (fwd)" is "Lunch"), to group messages
// into conversations.
func ThreadName(subject string) string {
	// A word is what may be a prefix, a blob what is in square brackets: the
	// name of a list, the counter of "Re[2]:" or a whole "[Fwd: subject]".
	wordStart, wordEnd := 0, 0
	hasWord := false
	inBlob, ignoreBlob := false, false
	// afterPrefix is set after a prefix with a blob, until its colon.
	afterPrefix := false
	blobHasPrefix := false

	nameStart, blobEnd := 0, 0
	forwardStart, forwardEnd := 0, 0

scan:
	for i, c := range subject {
		switch {
		case c == '[':
			if inBlob {
				break scan
			}
			if hasWord {
				if wordEnd == 0 {
					wordEnd = i
				}
				if !isPrefix(subject, wordStart, wordEnd, i) {
					break scan
				}
				afterPrefix = true
			}
			hasWord = false
			inBlob = true
		case c == ']' && inBlob:
			if blobHasPrefix && hasWord {
				forwardStart, forwardEnd = wordStart, i
			}
			if !afterPrefix {
				blobEnd = i + 1
			}
			inBlob, hasWord, blobHasPrefix, ignoreBlob = false, false, false, false
		case c == ':' && !inBlob:
			if afterPrefix == hasWord {
				break scan
			}
			if !afterPrefix {
				if wordEnd == 0 {
					wordEnd = i
				}
				if !isPrefix(subject, wordStart, wordEnd, i) {
					break scan
				}
			}
			afterPrefix = false
			nameStart = i + 1
			hasWord = false
		case c == ':' && !ignoreBlob:
			if wordEnd == 0 {
				wordEnd = i
			}
			switch word := lowerPrefix(between(subject, wordStart, wordEnd)); {
			case forwardPrefixes[word]:
				hasWord = false
				blobHasPrefix = true
			case blobHasPrefix && replyPrefixes[word]:
				hasWord = false
			default:
				ignoreBlob = true
			}
		case unicode.IsSpace(c):
			if wordEnd == 0 {
				wordEnd = i
			}
		case !hasWord:
			wordStart, wordEnd = i, 0
			hasWord = true
		case !inBlob && i-wordStart > maxPrefix:
			break scan
		}
	}

	if blobEnd > nameStart || forwardStart > nameStart && blobEnd > forwardStart {
		if name := trimForwarded(subject[blobEnd:]); name != "" {
			return name
		}
	}
	if forwardStart > nameStart {
		if name := trimForwarded(subject[forwardStart:forwardEnd]); name != "" {
			return name
		}
	}
	return trimForwarded(subject[nameStart:])
}

func between(s string, from, to int) string {
	if from > to {
		return ""
	}
	return s[from:to]
}

// lowerPrefix is the word in lower case, "" for one that is too long to be a
// prefix.
func lowerPrefix(word string) string {
	if len(word) > maxPrefix {
		return ""
	}
	// ToLower drops the dot that the Turkish prefixes in the lists keep.
	return strings.ToLower(strings.ReplaceAll(word, "İ", "i\u0307"))
}

// isPrefix says whether the word from start to end is a prefix, given where
// the colon or bracket after it is. "podaj dalej:" is a prefix of two words.
func isPrefix(subject string, start, end, separator int) bool {
	word := lowerPrefix(between(subject, start, end))
	if replyPrefixes[word] || forwardPrefixes[word] {
		return true
	}
	if end == separator {
		return !strings.HasPrefix(subject[separator:], "://") && isShortWord(word)
	}
	phrase := lowerPrefix(strings.TrimRightFunc(between(subject, start, separator), unicode.IsSpace))
	return replyPrefixes[phrase] || forwardPrefixes[phrase]
}

func isShortWord(word string) bool {
	if n := utf8.RuneCountInString(word); n == 0 || n > maxUnknownPrefix {
		return false
	}
	for _, c := range word {
		if !unicode.In(c, unicode.L, unicode.Nl, unicode.Other_Alphabetic) {
			return false
		}
	}
	return true
}

// trimForwarded removes the space around a subject and the "(fwd)" markers
// at its end.
func trimForwarded(name string) string {
	for {
		name = strings.TrimSpace(name)
		if !strings.HasSuffix(name, ")") {
			return name
		}
		open := strings.LastIndexByte(name, '(')
		if open < 0 {
			return name
		}
		// A single letter in parentheses is more likely a part of the subject
		// than a marker.
		if marker := name[open+1 : len(name)-1]; len(marker) < 2 || !forwardPrefixes[lowerPrefix(marker)] {
			return name
		}
		name = name[:open]
	}
}
