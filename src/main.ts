import "@fontsource-variable/inter";
import "@codeatlasdev/ui/styles/core.css";
import "./app.css";
import { colorScheme } from "@codeatlasdev/ui";
import { mount } from "svelte";
import App from "./App.svelte";
import { isDesktop } from "./lib/host";
import { importLegacyStorage } from "./lib/legacy-storage";

async function start() {
	if (isDesktop && (await importLegacyStorage())) {
		// The theme and the command palette read their entries as they load.
		location.reload();
		return;
	}
	colorScheme.init();
	mount(App, { target: document.getElementById("app")! });
}

void start();
