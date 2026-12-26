import type { ThemeOptions } from "@codeatlasdev/ui/vite";

const shared = {
	// Settings sections are outlines on the page, not raised sheets.
	"--ca-mat-thin-fill": "var(--ca-surface-base)",
	// The ring is drawn inside: panes, rows and square controls touch each other.
	"--ca-focus-ring-offset": "-2px",
	"--ca-highlight-edge": "var(--ca-border-width) solid var(--ca-focus-ring)",
};

/**
 * LowMail identity, taken from the logo: coral square (#ff6f59), ink
 * envelope (#171a17), paper flap (#f1f3ee). Coral is the signal colour;
 * zero radius, flat, no shadows or blur, like the other LowBloat apps.
 */
export const theme: ThemeOptions = {
	presets: [
		{
			id: "lowbloat",
			color: "#ff6f59",
			label: "LowMail",
			colors: {
				light: {
					brand: "#b3361f",
					background: "#f1f3ee",
					sunken: "#ebe7e1",
					surface: "#fcfaf7",
					overlay: "#fcfaf7",
					text: "#171a17",
					textSecondary: "#57504b",
					textHint: "#6b625c",
					borderSubtle: "#ddd5ce",
					border: "#b5aaa1",
					borderStrong: "#57504b",
					focusRing: "#c8462e",
					highlight: "#e9dcd5",
					highlightContrast: "#171a17",
					success: "#247a48",
					error: "#a1123c",
				},
				dark: {
					brand: "#ff8a77",
					background: "#171a17",
					sunken: "#121412",
					surface: "#1f2120",
					overlay: "#262826",
					text: "#f1f3ee",
					textSecondary: "#c4bdb6",
					textHint: "#aaa29b",
					borderSubtle: "#322f2d",
					border: "#47423f",
					borderStrong: "#aaa29b",
					focusRing: "#ff6f59",
					highlight: "#3b2f2c",
					highlightContrast: "#f1f3ee",
					success: "#7ac394",
					error: "#f48fb1",
				},
			},
		},
	],
	defaultPreset: "lowbloat",
	defaultScheme: "system",
	defaultStyle: "flat",
	look: "brand",
	fonts: {
		body: '"Inter Variable", Inter, "Segoe UI", system-ui, sans-serif',
		mono: '"Cascadia Mono", "Cascadia Code", Consolas, "SF Mono", monospace',
	},
	radius: 0,
	density: "compact",
	elevation: "none",
	motion: { enter: "none" },
	components: {
		field: { variant: "outlined" },
		switch: { thumbShadow: "none" },
	},
	overrides: {
		light: {
			"--ca-brand-fill": "#ff6f59",
			"--ca-brand-fill-hover": "#ff5a41",
			"--ca-brand-contrast": "#171a17",
			"--ca-brand-text": "#b3361f",
			"--ca-scrim-blur": "none",
			...shared,
		},
		dark: {
			"--ca-brand-fill": "#ff6f59",
			"--ca-brand-fill-hover": "#ff8a77",
			"--ca-brand-contrast": "#171a17",
			"--ca-brand-text": "#ffa999",
			"--ca-scrim-blur": "none",
			...shared,
		},
	},
};
