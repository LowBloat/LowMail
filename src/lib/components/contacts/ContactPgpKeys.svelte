<script lang="ts">
	/**
	 * The OpenPGP public keys of a contact's addresses: which have one (and
	 * where it came from), a WKD lookup for those without, removal.
	 */
	import { Badge, Button } from "@codeatlasdev/ui";
	import { KeyRound, Search } from "@lucide/svelte";
	import { groupFingerprint, pgp } from "../../state/pgp.svelte";
	import { t } from "../../i18n/index.svelte";

	let { emails }: { emails: string[] } = $props();

	const addresses = $derived(emails.map((e) => e.trim().toLowerCase()).filter((e) => e.includes("@")));

	$effect(() => {
		void pgp.loadPublic();
	});
</script>

{#if addresses.length}
	<div class="lm-contact-keys" data-testid="contact-pgp">
		<span class="lm-contact-keys__title">{t("pgp.contact.title")}</span>
		{#each addresses as email (email)}
			{@const k = pgp.publicKeyOf(email)}
			<div class="lm-contact-keys__row">
				<KeyRound size={15} aria-hidden="true" />
				<span class="lm-contact-keys__email">{email}</span>
				{#if k}
					<span class="lm-hint lm-contact-keys__fp" title={k.userId}>{groupFingerprint(k.fingerprint).slice(-19)}</span>
					<Badge tone="neutral" subtle size="sm">{t(`pgp.source.${k.source}`)}</Badge>
					<Button variant="ghost" size="sm" onclick={() => pgp.deletePublic(email)}>{t("action.remove")}</Button>
				{:else}
					<span class="lm-hint">{t("pgp.contact.none")}</span>
					<Button variant="ghost" size="sm" loading={pgp.busy} onclick={() => pgp.lookup(email)}>
						{#snippet leading()}<Search size={14} />{/snippet}
						{t("pgp.lookup.action")}
					</Button>
				{/if}
			</div>
		{/each}
	</div>
{/if}

<style>
	.lm-contact-keys {
		display: flex;
		flex-direction: column;
		gap: var(--ca-space-1-5);
	}
	.lm-contact-keys__title {
		font-size: var(--ca-font-size-button);
		font-weight: 550;
	}
	.lm-contact-keys__row {
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: var(--ca-space-2);
		font-size: var(--ca-font-size-button);
	}
	.lm-contact-keys__email {
		overflow-wrap: anywhere;
	}
	.lm-contact-keys__fp {
		font-family: var(--ca-font-mono);
	}
</style>
