import { expect, test, type Page } from "@playwright/test";
import { alice } from "./helpers";

/** The interface follows the browser's language; the other specs use English. */
test.use({ locale: "vi-VN" });

async function signInVietnamese(page: Page) {
	await page.goto("/");
	await expect(page.getByRole("heading", { name: "Đăng nhập" })).toBeVisible();
	await page.getByRole("textbox", { name: "Email" }).fill(alice.email);
	await page.getByRole("textbox", { name: "Mật khẩu", exact: true }).fill(alice.password);
	await page.getByRole("button", { name: "Đăng nhập", exact: true }).click();
	await expect(page.getByRole("listbox", { name: "Hộp thư đến", exact: true })).toBeVisible();
}

test("a Vietnamese browser gets the interface in Vietnamese", async ({ page }) => {
	await signInVietnamese(page);
	await expect(page.locator("html")).toHaveAttribute("lang", "vi");
	await expect(page.getByRole("tree", { name: "Thư mục" }).getByRole("button", { name: /Thư nháp/ })).toBeVisible();

	// The reply quotes the message in Vietnamese too: those words come from the server.
	await page.getByRole("listbox", { name: "Hộp thư đến", exact: true }).getByRole("option").first().click();
	await page.keyboard.press("r");
	const body = page.locator('iframe[title="Nội dung thư"]').contentFrame().locator("body");
	await expect(body).toContainText("đã viết:");
});

test("the palette finds commands typed without accents", async ({ page }) => {
	await signInVietnamese(page);
	await page.keyboard.press("Control+k");
	const palette = page.getByRole("dialog", { name: "Bảng lệnh" });
	await palette.getByRole("textbox", { name: "Tìm kiếm" }).fill("di toi danh ba");
	await expect(palette.getByRole("option", { name: "Đi tới danh bạ" })).toBeVisible();
});

test("the agenda's week starts on Monday", async ({ page }) => {
	await signInVietnamese(page);
	await page.getByRole("navigation", { name: "Điều hướng chính" }).getByRole("button", { name: "Lịch", exact: true }).last().click();
	await expect(page.getByRole("grid").getByRole("columnheader").first()).toHaveText(/2/);
	await expect(page.getByRole("grid").getByRole("columnheader").last()).toHaveText(/CN/);
});
