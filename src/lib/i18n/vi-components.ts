import type { Messages } from "@codeatlasdev/ui";

/** The text groups of the components LowMail uses. The texts of others show in English. */
type Used =
	| "alert"
	| "alertDialog"
	| "autosave"
	| "avatar"
	| "badge"
	| "button"
	| "calendar"
	| "commandPalette"
	| "common"
	| "copyButton"
	| "copyField"
	| "dialog"
	| "drawer"
	| "externalLink"
	| "fieldCounter"
	| "lightbox"
	| "numberField"
	| "progress"
	| "select"
	| "sheet"
	| "shortcut"
	| "skipLink"
	| "spinner"
	| "textField"
	| "toast"
	| "windowChrome";

/** The component library's own texts in Vietnamese: it brings only English and Portuguese. */
export const viComponents: Pick<Messages, Used> = {
	alert: { dismiss: "Đóng cảnh báo" },
	alertDialog: {
		confirm: "Xác nhận",
		cancel: "Hủy",
		typeToConfirm: (text) => `Nhập ${text} để xác nhận`,
	},
	autosave: {
		saving: "Đang lưu…",
		saved: "Đã lưu",
		error: "Không lưu được. Nội dung của bạn vẫn còn ở đây.",
		retry: "Thử lại",
	},
	avatar: {
		status: { online: "Trực tuyến", offline: "Ngoại tuyến", away: "Vắng mặt", busy: "Bận" },
		speaking: "Đang nói",
	},
	badge: {
		new: "Mới",
		notifications: (count) => `${count} thông báo`,
	},
	button: { loaded: "Đã tải xong" },
	calendar: {
		label: "Ngày",
		rangeLabel: "Khoảng ngày",
		previousMonth: "Tháng trước",
		nextMonth: "Tháng sau",
		openCalendar: "Mở lịch",
		clearDate: "Xóa ngày",
		clearDates: "Xóa các ngày",
	},
	commandPalette: {
		dialog: "Bảng lệnh",
		commands: "Lệnh",
		placeholder: "Tìm kiếm…",
		empty: (query) => `Không có kết quả cho “${query}”`,
		searching: "Đang tìm…",
		searchFailed: "Tìm kiếm không thành công",
		resultCount: (n) => `${n} kết quả`,
		actions: "Thao tác",
		trigger: "Tìm kiếm",
	},
	common: {
		close: "Đóng",
		back: "Quay lại",
		copy: "Sao chép",
		copied: "Đã sao chép",
		clear: "Xóa",
		search: "Tìm kiếm",
		loading: "Đang tải…",
		dismiss: "Bỏ qua",
		new: "Mới",
		noResults: "Không có kết quả",
		of: "trên",
		optional: "không bắt buộc",
	},
	copyButton: { label: "Sao chép", copied: "Đã sao chép", failed: "Không sao chép được" },
	copyField: { copy: "Sao chép", reveal: "Hiện giá trị", hide: "Ẩn giá trị" },
	dialog: { close: "Đóng" },
	drawer: { close: "Đóng", resize: "Đổi kích thước khung" },
	externalLink: { newTab: "mở trong thẻ mới" },
	fieldCounter: {
		count: (n, max) => `${n}/${max}`,
		used: (n, max) => `${n} trên ${max} ký tự`,
	},
	lightbox: {
		close: "Đóng",
		previous: "Trước",
		next: "Tiếp theo",
		download: "Tải xuống",
		counter: (n, total) => `${n} / ${total}`,
	},
	numberField: { decrease: "Giảm", increase: "Tăng", invalid: "Hãy nhập một số hợp lệ" },
	progress: {
		target: (value, max, target) => `${value} trên ${max}, mục tiêu ${target}`,
		over: (value, max) => `${value} trên ${max}`,
		ahead: "đã đạt mục tiêu",
		"on-pace": "đúng tiến độ",
		behind: "chậm tiến độ",
	},
	select: { placeholder: "Chọn…", required: "bắt buộc" },
	sheet: { close: "Đóng", panel: "Khung" },
	shortcut: {
		command: "Command",
		control: "Control",
		shift: "Shift",
		option: "Option",
		alt: "Alt",
		enter: "Enter",
		escape: "Esc",
		backspace: "Backspace",
		delete: "Delete",
		tab: "Tab",
		space: "Phím cách",
		up: "Mũi tên lên",
		down: "Mũi tên xuống",
		left: "Mũi tên trái",
		right: "Mũi tên phải",
		sequence: "rồi",
	},
	skipLink: { label: "Chuyển đến nội dung" },
	spinner: { label: "Đang tải…", stillLoading: "Vẫn đang tải…" },
	textField: { showPassword: "Hiện mật khẩu", hidePassword: "Ẩn mật khẩu" },
	toast: {
		region: "Thông báo",
		regionAt: (position) => {
			const places: Record<string, string> = {
				"top-left": "góc trên bên trái",
				"top-center": "giữa phía trên",
				"top-right": "góc trên bên phải",
				"bottom-left": "góc dưới bên trái",
				"bottom-center": "giữa phía dưới",
				"bottom-right": "góc dưới bên phải",
			};
			return `Thông báo, ${places[position] ?? position}`;
		},
		dismiss: "Bỏ qua",
		kind: { success: "Thành công", error: "Lỗi", warning: "Cảnh báo", info: "Thông tin" },
		repeated: (n) => `Lặp lại ${n} lần`,
	},
	windowChrome: {
		minimize: "Thu nhỏ",
		maximize: "Phóng to",
		restore: "Khôi phục",
		close: "Đóng",
		captions: "Nút điều khiển cửa sổ",
		appMenu: "Menu ứng dụng",
	},
};
