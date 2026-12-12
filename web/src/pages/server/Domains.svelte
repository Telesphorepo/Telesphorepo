<!--
  Domains: bird's-eye map and manager for every hostname this server answers for.
  - All domains (settings.general, GET /api/domains): canonical address, redirect aliases,
    repository domains (with format icons and links to each repo's settings), and module service
    hosts (self-described by each module's HostSpec with a jump link to its owning settings page).
  - Canonical address (base_url): single form for the server's public URL.
  - Redirect aliases (alias_domains): hostnames that 308-redirect GET/HEAD to the canonical URL.
  - Repository domains (repo_domains): hostnames that serve one repository's files at their root
    (mirrors the Domains card on each repository's Overview page).
  - Module domain settings: any settings group with page === "/settings/domains" other than
    "domains" (such as Nexus URL redirects, gated by its own permission).
-->
<script lang="ts">
  import { toast } from "svelte-sonner";
  import type { PageProps } from "$lib/router.svelte";
  import { href, repoSettingsPath } from "$lib/router.svelte";
  import { auth } from "$lib/auth.svelte";
  import { api, type DomainsOverview, type Setting, type Settings, type SettingsMoveStarted } from "$lib/api";
  type DomainRepo = DomainsOverview["repos"][number];
  import { formats } from "$lib/formats/registry.svelte";
  import { Resource, type TableSource } from "$lib/load.svelte";
  import { Button } from "$lib/components/ui/button";
  import { Input } from "$lib/components/ui/input";
  import PageHeader from "$lib/components/PageHeader.svelte";
  import Section from "$lib/components/Section.svelte";
  import FormPage from "$lib/components/FormPage.svelte";
  import ItemList from "$lib/components/ItemList.svelte";
  import FormatIcon from "$lib/components/FormatIcon.svelte";
  import RepoPicker from "$lib/components/RepoPicker.svelte";
  import StatusBadge, { type Tone } from "$lib/components/StatusBadge.svelte";
  import CompactEmpty from "$lib/components/CompactEmpty.svelte";
  import Loading from "$lib/components/Loading.svelte";
  import ErrorState from "$lib/components/ErrorState.svelte";
  import SettingsGroupForm from "$lib/components/SettingsGroupForm.svelte";
  import ShortFormDialog from "$lib/components/ShortFormDialog.svelte";
  import ConfirmDialog from "$lib/components/ConfirmDialog.svelte";
  import FormField from "$lib/components/FormField.svelte";
  import GlobeIcon from "@lucide/svelte/icons/globe";
  import ArrowRightIcon from "@lucide/svelte/icons/arrow-right";
  import ServerIcon from "@lucide/svelte/icons/server";
  import PlusIcon from "@lucide/svelte/icons/plus";

  let {}: PageProps = $props();

  const fid = $props.id();
  const canGeneral = $derived(auth.can("settings.general"));
  const settings = new Resource(() => api.settings.get());
  const overview = auth.can("settings.general") ? new Resource(() => api.domains()) : null;

  const domainSettings = $derived((settings.data?.groups.find((g) => g.id === "domains")?.settings ?? []) as Setting[]);
  const baseURLSetting = $derived(domainSettings.find((s) => s.key === "base_url"));
  const aliasesSetting = $derived(domainSettings.find((s) => s.key === "alias_domains"));
  const repoDomainsSetting = $derived(domainSettings.find((s) => s.key === "repo_domains"));

  // Module settings groups mounted on this page (e.g. Nexus URL redirects).
  const moduleGroups = $derived(
    (settings.data?.groups ?? []).filter((g) => g.page === "/settings/domains" && g.id !== "domains" && g.settings.length > 0),
  );
  const moduleSettings = $derived(moduleGroups.flatMap((g) => g.settings));
  const moduleSections = $derived(moduleGroups.map((g) => ({ title: g.label, keys: g.settings.map((s) => s.key) })));

  const aliases = $derived(((aliasesSetting?.value as string[] | null) ?? []).filter(Boolean));
  const repoLines = $derived(((repoDomainsSetting?.value as string[] | null) ?? []).filter(Boolean));
  const baseURLValue = $derived(String(baseURLSetting?.value ?? ""));

  // --- Bird's-eye host map ---
  type MapRow = {
    key: string;
    host: string;
    kind: "canonical" | "alias" | "repo" | "service";
    badge: string;
    tone: Tone;
    detail: string;
    format?: string;
    href?: string;
    linkLabel?: string;
  };

  const mapRows = $derived.by((): MapRow[] => {
    const d: DomainsOverview | undefined = overview?.data;
    if (!d) return [];
    const out: MapRow[] = [];
    if (d.canonical.host) {
      out.push({
        key: `canonical:${d.canonical.host}`,
        host: d.canonical.host,
        kind: "canonical",
        badge: "Canonical",
        tone: "success",
        detail: d.canonical.url,
      });
    }
    for (const h of d.aliases) {
      out.push({
        key: `alias:${h}`,
        host: h,
        kind: "alias",
        badge: "Redirect",
        tone: "info",
        detail: d.canonical.url ? `Redirects to ${d.canonical.url}` : "Redirects to canonical address",
      });
    }
    for (const r of d.repos) {
      out.push({
        key: `repo:${r.host}`,
        host: r.host,
        kind: "repo",
        badge: "Repository",
        tone: "neutral",
        detail: `Serves ${r.repo}`,
        format: r.format,
        href: href(repoSettingsPath(r.repo)),
        linkLabel: r.repo,
      });
    }
    for (const s of d.service) {
      out.push({
        key: `service:${s.host}`,
        host: s.host,
        kind: "service",
        badge: s.label,
        tone: "neutral",
        detail: s.detail,
        href: s.page ? href(s.page) : undefined,
        linkLabel: s.page ? "Configure" : undefined,
      });
    }
    return out;
  });

  const mapSource: TableSource<MapRow> = {
    get items() {
      return mapRows;
    },
    get loading() {
      return !!overview && overview.loading && !overview.data;
    },
    get error() {
      return overview?.error ?? "";
    },
    reload: () => overview?.reload(),
  };

  function onSettingsSaved(result: Settings | SettingsMoveStarted) {
    if ("groups" in result) settings.data = result;
    else settings.reload();
    overview?.reload();
  }

  async function patchDomainSetting(patch: Record<string, unknown>) {
    const result = await api.settings.patch(patch);
    if ("groups" in result) settings.data = result;
    else await settings.reload();
    await overview?.reload();
  }

  // --- Redirect aliases ---
  const canEditAliases = $derived(!!aliasesSetting && !aliasesSetting.locked && !!baseURLValue);
  const aliasSource: TableSource<string> = {
    get items() {
      return aliases;
    },
    get loading() {
      return settings.loading && !settings.data;
    },
    get error() {
      return settings.error ?? "";
    },
    reload: settings.reload,
  };

  let addAliasOpen = $state(false);
  let aliasHost = $state("");
  function startAddAlias() {
    aliasHost = "";
    addAliasOpen = true;
  }
  async function addAlias() {
    const h = aliasHost.trim().toLowerCase();
    await patchDomainSetting({ alias_domains: [...aliases, h] });
    toast.success(`${h} now redirects to ${overview?.data?.canonical.host || baseURLValue}`);
  }

  let removingAlias = $state<string | null>(null);
  let confirmRemoveAlias = $state(false);
  async function removeAlias() {
    if (!removingAlias) return;
    const h = removingAlias;
    await patchDomainSetting({ alias_domains: aliases.filter((a) => a !== h) });
    toast.success(`Removed redirect alias ${h}`);
  }

  // --- Repository domains ---
  const canEditRepos = $derived(!!repoDomainsSetting && !repoDomainsSetting.locked);
  const repoRows = $derived.by((): DomainRepo[] => {
    const byHost = new Map((overview?.data?.repos ?? []).map((r) => [r.host, r]));
    return repoLines.map((line) => {
      const [host, repo = ""] = line.split("=");
      return byHost.get(host) ?? { host, repo, format: "" };
    });
  });
  const repoSource: TableSource<DomainRepo> = {
    get items() {
      return repoRows;
    },
    get loading() {
      return settings.loading && !settings.data;
    },
    get error() {
      return settings.error ?? "";
    },
    reload: settings.reload,
  };

  let addRepoOpen = $state(false);
  let repoDomainHost = $state("");
  let repoDomainTarget = $state("");
  function startAddRepo() {
    repoDomainHost = "";
    repoDomainTarget = "";
    addRepoOpen = true;
  }
  async function addRepoDomain() {
    const h = repoDomainHost.trim().toLowerCase();
    const r = repoDomainTarget.trim();
    await patchDomainSetting({ repo_domains: [...repoLines, `${h}=${r}`] });
    toast.success(`${h} now serves ${r}`);
  }

  let removingRepo = $state<DomainRepo | null>(null);
  let confirmRemoveRepo = $state(false);
  async function removeRepoDomain() {
    if (!removingRepo) return;
    const target = removingRepo;
    await patchDomainSetting({ repo_domains: repoLines.filter((l) => l.split("=")[0] !== target.host) });
    toast.success(`Removed repository domain ${target.host}`);
  }

  const linkClass = "rounded-sm text-link underline-offset-4 hover:underline";
</script>

<PageHeader title="Domains" description="Your server's primary address, redirect domains, repository domains, and service hosts." />

{#if settings.loading && !settings.data}
  <Loading rows={6} />
{:else if settings.error && !settings.data}
  <ErrorState error={settings.error} onRetry={settings.reload} />
{:else}
  {#if canGeneral}
    <Section title="All domains" description="Every active domain on this server and what it serves.">
      <ItemList source={mapSource} caption="All domains" key={(r) => r.key}>
        {#snippet leading(r)}
          {#if r.format}
            <FormatIcon format={r.format} class="size-5" />
          {:else if r.kind === "alias"}
            <ArrowRightIcon class="size-5 text-muted-foreground" />
          {:else if r.kind === "service"}
            <ServerIcon class="size-5 text-muted-foreground" />
          {:else}
            <GlobeIcon class="size-5 text-muted-foreground" />
          {/if}
        {/snippet}
        {#snippet title(r)}<span class="font-mono text-sm">{r.host}</span>{/snippet}
        {#snippet badges(r)}<StatusBadge tone={r.tone}>{r.badge}</StatusBadge>{/snippet}
        {#snippet meta(r)}{r.detail}{/snippet}
        {#snippet trailing(r)}
          {#if r.href && r.linkLabel}
            <a class="{linkClass} text-meta" href={r.href}>{r.linkLabel}</a>
          {/if}
        {/snippet}
        {#snippet empty()}
          <CompactEmpty icon={GlobeIcon} text="No canonical address set yet. Set one below to lock the server to its domains." />
        {/snippet}
      </ItemList>
    </Section>

    {#if baseURLSetting}
      <FormPage>
        <SettingsGroupForm
          settings={[baseURLSetting]}
          label="Canonical address"
          sections={[
            {
              title: "Canonical address",
              description: "The primary address people and package managers use to reach this server.",
              keys: ["base_url"],
            },
          ]}
          fields={{
            base_url: {
              label: "Canonical URL",
              placeholder: "https://packages.example.com",
            },
          }}
          onSaved={onSettingsSaved}
        />
      </FormPage>
    {/if}

    {#if aliasesSetting}
      <Section
        title="Redirect aliases"
        description="Secondary domains that permanently redirect visitors and downloads to your canonical address, keeping the rest of the URL intact. Publishing is disabled on redirect domains."
      >
        {#snippet actions()}
          {#if aliasesSetting.locked}
            <StatusBadge title="The environment variable {aliasesSetting.env} sets the redirect aliases. Remove it to change them here.">Set by {aliasesSetting.env}</StatusBadge>
          {:else if aliases.length && baseURLValue}
            <Button variant="outline" size="sm" onclick={startAddAlias}><PlusIcon />Add alias</Button>
          {/if}
        {/snippet}
        <ItemList source={aliasSource} caption="Redirect aliases" key={(a) => a}>
          {#snippet leading()}<ArrowRightIcon class="size-5 text-muted-foreground" />{/snippet}
          {#snippet title(a)}<span class="font-mono text-sm">{a}</span>{/snippet}
          {#snippet meta()}Redirects to {baseURLValue || "the canonical address"}{/snippet}
          {#snippet trailing(a)}
            {#if !aliasesSetting.locked}
              <Button
                variant="ghost"
                size="sm"
                class="hover:bg-destructive/10 hover:text-destructive"
                onclick={() => {
                  removingAlias = a;
                  confirmRemoveAlias = true;
                }}>Remove</Button
              >
            {/if}
          {/snippet}
          {#snippet empty()}
            <CompactEmpty
              icon={ArrowRightIcon}
              text={baseURLValue
                ? "None yet. Add alternate or old domains to forward visitors and downloads to your canonical address."
                : "Set the canonical address above before adding redirect aliases."}
            >
              {#if canEditAliases}
                <Button size="sm" variant="outline" onclick={startAddAlias}><PlusIcon />Add alias</Button>
              {/if}
            </CompactEmpty>
          {/snippet}
        </ItemList>
      </Section>
    {/if}

    {#if repoDomainsSetting}
      <Section
        title="Repository domains"
        description="Custom domains that serve a single repository's files directly for downloads. You can also manage these on each repository's Overview tab."
      >
        {#snippet actions()}
          {#if repoDomainsSetting.locked}
            <StatusBadge title="The environment variable {repoDomainsSetting.env} sets the repository domains. Remove it to change them here.">Set by {repoDomainsSetting.env}</StatusBadge>
          {:else if repoRows.length}
            <Button variant="outline" size="sm" onclick={startAddRepo}><PlusIcon />Add repository domain</Button>
          {/if}
        {/snippet}
        <ItemList source={repoSource} caption="Repository domains" key={(r) => r.host}>
          {#snippet leading(r)}
            {#if r.format}<FormatIcon format={r.format} class="size-5" />{:else}<GlobeIcon class="size-5 text-muted-foreground" />{/if}
          {/snippet}
          {#snippet title(r)}<span class="font-mono text-sm">{r.host}</span>{/snippet}
          {#snippet meta(r)}Serves <a class={linkClass} href={href(repoSettingsPath(r.repo))}>{r.repo}</a>{/snippet}
          {#snippet trailing(r)}
            {#if canEditRepos}
              <Button
                variant="ghost"
                size="sm"
                class="hover:bg-destructive/10 hover:text-destructive"
                onclick={() => {
                  removingRepo = r;
                  confirmRemoveRepo = true;
                }}>Remove</Button
              >
            {/if}
          {/snippet}
          {#snippet empty()}
            <CompactEmpty icon={GlobeIcon} text="None yet. Point a domain like updater.example.com directly at a repository's files.">
              {#if canEditRepos}
                <Button size="sm" variant="outline" onclick={startAddRepo}><PlusIcon />Add repository domain</Button>
              {/if}
            </CompactEmpty>
          {/snippet}
        </ItemList>
      </Section>
    {/if}
  {/if}

  {#if moduleSettings.length > 0}
    <FormPage>
      <SettingsGroupForm
        settings={moduleSettings}
        label="Domain settings"
        sections={moduleSections}
        onSaved={onSettingsSaved}
      />
    </FormPage>
  {/if}
{/if}

<ShortFormDialog
  bind:open={addAliasOpen}
  title="Add a redirect alias"
  description="Point the domain at this server first. Visitors and downloads will be permanently redirected to {baseURLValue}."
  submitLabel="Add alias"
  canSubmit={!!aliasHost.trim()}
  onSubmit={addAlias}
>
  <FormField label="Domain" for="{fid}-alias" hint="Domain name only, without https:// (for example packages.example.org).">
    <Input id="{fid}-alias" bind:value={aliasHost} placeholder="packages.example.org" autocomplete="off" spellcheck={false} />
  </FormField>
</ShortFormDialog>

<ConfirmDialog
  bind:open={confirmRemoveAlias}
  title="Remove redirect alias {removingAlias ?? ''}?"
  confirmLabel="Remove alias"
  destructive
  changes={removingAlias ? [`${removingAlias} stops redirecting to ${baseURLValue || "the canonical address"}`] : []}
  onConfirm={removeAlias}
/>

<ShortFormDialog
  bind:open={addRepoOpen}
  title="Add a repository domain"
  description="Point the domain at this server first. Visitors and clients can download files from the chosen repository directly at this domain."
  submitLabel="Add repository domain"
  canSubmit={!!repoDomainHost.trim() && !!repoDomainTarget.trim()}
  onSubmit={addRepoDomain}
>
  <FormField label="Domain" for="{fid}-repo-host" hint="Domain name only, without https:// (for example updater.example.com).">
    <Input id="{fid}-repo-host" bind:value={repoDomainHost} placeholder="updater.example.com" autocomplete="off" spellcheck={false} />
  </FormField>
  <FormField label="Repository" for="{fid}-repo-target">
    <RepoPicker
      id="{fid}-repo-target"
      value={repoDomainTarget}
      all={false}
      keep={(r) => formats.get(r.format)?.repo_rooted ?? true}
      onchange={(name) => (repoDomainTarget = name)}
      class="w-full"
    />
  </FormField>
</ShortFormDialog>

<ConfirmDialog
  bind:open={confirmRemoveRepo}
  title="Remove repository domain {removingRepo?.host ?? ''}?"
  confirmLabel="Remove domain"
  destructive
  changes={removingRepo ? [`${removingRepo.host} stops serving ${removingRepo.repo}`] : []}
  onConfirm={removeRepoDomain}
/>
