<script lang="ts">
	/**
	 * SPF / DKIM / DMARC as checked by the receiving server (the trusted
	 * Authentication-Results), as three small pills; the popover lists the
	 * details the server reported.
	 */
	import { Badge, Popover } from "@codeatlasdev/ui";
	import { ShieldAlert, ShieldCheck, ShieldQuestionMark } from "@lucide/svelte";
	import { t } from "../../i18n/index.svelte";
	import type { AuthCheck, AuthResult, AuthSummary } from "../../types";

	let { auth }: { auth: AuthSummary } = $props();

	type Tone = "success" | "danger" | "warning" | "neutral";

	function tone(result: AuthResult | undefined): Tone {
		if (result === "pass") return "success";
		if (result === "fail" || result === "permerror") return "danger";
		if (result === "softfail" || result === "temperror" || result === "policy") return "warning";
		return "neutral";
	}

	function resultLabel(result: AuthResult | undefined): string {
		switch (result) {
			case "pass":
				return t("trust.result.pass");
			case "fail":
				return t("trust.result.fail");
			case "softfail":
				return t("trust.result.softfail");
			case "neutral":
				return t("trust.result.neutral");
			case "temperror":
				return t("trust.result.temperror");
			case "permerror":
				return t("trust.result.permerror");
			case "policy":
				return t("trust.result.policy");
			default:
				return t("trust.result.none");
		}
	}

	const checks = $derived<{ id: string; name: string; check: AuthCheck | null }[]>([
		{ id: "spf", name: "SPF", check: auth.spf },
		{ id: "dkim", name: "DKIM", check: auth.dkim },
		{ id: "dmarc", name: "DMARC", check: auth.dmarc },
	]);

	const verdictLabel = $derived(auth.verdict === "pass" ? t("trust.auth.pass") : auth.verdict === "fail" ? t("trust.auth.fail") : t("trust.auth.partial"));
	const summary = $derived(`${verdictLabel}: ${checks.map((c) => `${c.name} ${resultLabel(c.check?.result)}`).join(", ")}`);
</script>

<Popover align="start">
	{#snippet triggerChild(props)}
		<button {...props} type="button" class="lm-auth" class:lm-auth--pass={auth.verdict === "pass"} class:lm-auth--fail={auth.verdict === "fail"} aria-label={summary} title={summary}>
			{#if auth.verdict === "pass"}
				<ShieldCheck size={14} aria-hidden="true" />
			{:else if auth.verdict === "fail"}
				<ShieldAlert size={14} aria-hidden="true" />
			{:else}
				<ShieldQuestionMark size={14} aria-hidden="true" />
			{/if}
			{#each checks as c (c.id)}
				<Badge tone={tone(c.check?.result)} subtle size="sm">{c.name}</Badge>
			{/each}
		</button>
	{/snippet}
	<div class="lm-auth__details">
		<p class="lm-auth__title">{verdictLabel}</p>
		{#if auth.server}
			<p class="lm-hint">{t("trust.auth.checkedBy", { server: auth.server })}</p>
		{/if}
		<dl>
			{#each checks as c (c.id)}
				<dt>{c.name}</dt>
				<dd>
					<Badge tone={tone(c.check?.result)} subtle size="sm">{resultLabel(c.check?.result)}</Badge>
					{#if c.check?.details.length}
						<ul class="lm-auth__props">
							{#each c.check.details as d, i (i)}
								<li>{d}</li>
							{/each}
						</ul>
					{:else if !c.check}
						<span class="lm-hint">{t("trust.auth.notReported")}</span>
					{/if}
				</dd>
			{/each}
		</dl>
	</div>
</Popover>

<style>
	.lm-auth {
		display: inline-flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--ca-space-1);
		min-height: var(--lm-tool-sm);
		padding: var(--ca-space-0-5) var(--ca-space-1-5);
		border: 1px solid var(--ca-edge-surface);
		background: transparent;
		color: var(--ca-text-secondary);
		font: inherit;
		cursor: pointer;
	}
	.lm-auth:hover {
		background: var(--lm-row-hover);
	}
	.lm-auth--pass {
		color: var(--ca-semantic-success, var(--ca-text-secondary));
	}
	.lm-auth--fail {
		color: var(--lm-danger);
		border-color: var(--lm-danger);
	}
	.lm-auth__details {
		max-width: var(--lm-popover-w);
		font-size: var(--ca-font-size-button);
	}
	.lm-auth__details p {
		margin: 0;
	}
	.lm-auth__title {
		font-weight: 650;
	}
	.lm-auth__details dl {
		display: grid;
		grid-template-columns: max-content 1fr;
		gap: var(--ca-space-2) var(--ca-space-3-5);
		margin: var(--ca-space-3) 0 0;
	}
	.lm-auth__details dt {
		color: var(--ca-text-secondary);
		font-weight: 600;
	}
	.lm-auth__details dd {
		margin: 0;
		min-width: 0;
	}
	.lm-auth__props {
		list-style: none;
		margin: var(--ca-space-1) 0 0;
		padding: 0;
		font-family: var(--ca-font-mono);
		font-size: var(--ca-font-size-body2);
		color: var(--ca-text-secondary);
		overflow-wrap: anywhere;
	}
</style>
