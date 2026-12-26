import { describe, expect, test } from "bun:test";
import { mentionsAttachment } from "./attachment-reminder";

describe("the attachment reminder", () => {
	test("knows the words of each language", () => {
		for (const text of [
			"Segue em anexo o contrato",
			"As notas foram anexadas.",
			"See the attached file",
			"Two attachments",
			"Em gửi anh báo giá đính kèm.",
			"Đính kèm là hợp đồng",
			"Tôi gửi kèm hóa đơn",
			"Xem file kèm theo nhé",
			"tệp đính kèm".normalize("NFD"),
			"the file is\nattached",
		])
			expect([text, mentionsAttachment(text)]).toEqual([text, true]);
	});

	test("not inside other words", () => {
		for (const text of ["reattached", "unattached", "anexou", "Cho em một ly cà phê kèm bánh", "Hẹn gặp anh ngày mai", ""]) expect([text, mentionsAttachment(text)]).toEqual([text, false]);
	});
});
