/** What people write when a file goes with the message, in the interface's languages. */
const WORDS = [
	"anexo",
	"anexa",
	"anexad[oa]s?",
	"attach(?:ed|ment|ments)?",
	"enclosed",
	"đính kèm",
	"gửi kèm",
	"(?:tệp|file|tập tin|ảnh|hình|tài liệu|hồ sơ|hóa đơn|hoá đơn) kèm(?: theo)?",
];

// \b only knows ASCII letters: it sees no word start before "đ".
const MENTION = new RegExp(`(?<![\\p{L}\\p{N}_])(?:${WORDS.join("|")})(?![\\p{L}\\p{N}_])`, "iu");

/** Whether the text speaks of a file sent with it. */
export function mentionsAttachment(text: string): boolean {
	return MENTION.test(text.normalize("NFC").replace(/\s+/g, " "));
}
