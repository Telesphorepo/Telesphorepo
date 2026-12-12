<!--
  Network and proxy (Network permission): the trusted proxies, in plain words, and the address
  probe hosts. The server takes the visitor's address from X-Forwarded-For only when the
  connection comes from a trusted proxy: none, a proxy on this machine or network ("private" in
  the setting trusted_proxies), Cloudflare (the IP list cloudflare, through
  /api/network/trusted-proxies) or specific addresses (each private one labeled as on this machine
  or network). The probe hosts (network.probe_hosts: an IPv4-only and an IPv6-only host name)
  let Add my address on the Access tab learn both addresses of a network.
  The allowed networks of a repository live on its Access tab and in Networks, not here.
  Proxies that sent forwarded headers without being trusted show as detected proxies, each with
  Trust. The other trusted proxies (addresses, and network lists other than Cloudflare) are a
  RangeGrid. The Caddyfile is the recommended setup.
-->
<script lang="ts">
  import { untrack } from "svelte";
  import { toast } from "svelte-sonner";
  import type { PageProps } from "$lib/router.svelte";
  import { href } from "$lib/router.svelte";
  import { auth } from "$lib/auth.svelte";
  import { api, ApiError, errorMessage, type ProxyCandidate, type Setting, type Settings, type SettingsMoveStarted, type TrustedProxyLists } from "$lib/api";
  import { Resource, listOf } from "$lib/load.svelte";
  import { Draft } from "$lib/unsaved.svelte";
  import { count } from "$lib/words";
  import { Button } from "$lib/components/ui/button";
  import { Checkbox } from "$lib/components/ui/checkbox";
  import { Input } from "$lib/components/ui/input";
  import { Label } from "$lib/components/ui/label";
  import PageHeader from "$lib/components/PageHeader.svelte";
  import TabNav from "$lib/components/TabNav.svelte";
  import FormPage from "$lib/components/FormPage.svelte";
  import FormSection from "$lib/components/FormSection.svelte";
  import SettingsGroupForm from "$lib/components/SettingsGroupForm.svelte";
  import ItemList from "$lib/components/ItemList.svelte";
  import RangeGrid from "$lib/components/RangeGrid.svelte";
  import CopyButton from "$lib/components/CopyButton.svelte";
  import CompactEmpty from "$lib/components/CompactEmpty.svelte";
  import RangePaste from "$lib/components/RangePaste.svelte";
  import OptionRow from "$lib/components/OptionRow.svelte";
  import StatusBadge from "$lib/components/StatusBadge.svelte";
  import RelativeTime from "$lib/components/RelativeTime.svelte";
  import CodeBlock from "$lib/components/CodeBlock.svelte";
  import LearnMore from "$lib/components/LearnMore.svelte";
  import ErrorState from "$lib/components/ErrorState.svelte";
  import Loading from "$lib/components/Loading.svelte";
  import SaveBar from "$lib/components/SaveBar.svelte";
  import ConfirmDialog from "$lib/components/ConfirmDialog.svelte";
  import WaypointsIcon from "@lucide/svelte/icons/waypoints";
  import ListIcon from "@lucide/svelte/icons/list";
  import LockIcon from "@lucide/svelte/icons/lock";

  let { query }: PageProps = $props();

  const canNetwork = $derived(auth.can("network.manage"));
  const canGeneral = $derived(auth.can("settings.general"));
  const tab = $derived<"proxy" | "tls">(query.get("tab") === "tls" && canGeneral ? "tls" : canNetwork ? "proxy" : "tls");
  const tabs = $derived([
    ...(canNetwork ? [{ label: "Reverse proxy", href: href("/settings/proxy"), active: tab === "proxy", icon: WaypointsIcon }] : []),
    ...(canGeneral ? [{ label: "TLS & direct uploads", href: href("/settings/proxy", { tab: "tls" }), active: tab === "tls", icon: LockIcon }] : []),
  ]);

  const id = $props.id();
  const settings = new Resource(() => api.settings.get());
  const candidates = auth.can("network.manage") ? new Resource(() => api.network.proxyCandidates()) : null;
  const trusted = auth.can("network.manage") ? new Resource(() => api.trustedProxies.get()) : null;
  const ipLists = auth.can("network.manage") ? new Resource(() => api.ipLists.list()) : null;
  const cloudflareID = $derived(ipLists?.data?.find((l) => l.name === "cloudflare")?.id ?? 0);
  // Cloudflare named by TR_TRUSTED_PROXIES: it changes only with the environment.
  const envCloudflare = $derived(!!trusted?.data?.env_lists.includes("cloudflare"));

  const all = $derived((settings.data?.groups ?? []).flatMap((g) => g.settings));
  const setting = $derived<Setting | undefined>(all.find((s) => s.key === "trusted_proxies"));
  const baseURL = $derived(String(all.find((s) => s.key === "base_url")?.value ?? ""));
  const locked = $derived(!!setting?.locked);
  const probeSetting = $derived<Setting | undefined>(all.find((s) => s.key === "network.probe_hosts"));

  const tlsGroups = $derived(
    (settings.data?.groups ?? []).filter((g) => g.page === "/settings/proxy" && g.id !== "network" && g.settings.length > 0),
  );
  const tlsSettings = $derived(tlsGroups.flatMap((g) => g.settings));
  const tlsSections = $derived(tlsGroups.map((g) => ({ title: g.label, keys: g.settings.map((s) => s.key) })));
  function savedTLS(result: Settings | SettingsMoveStarted) {
    if ("groups" in result) settings.data = result;
    else settings.reload();
  }

  // What the page edits: the literal entries of the setting (private and addresses), the IP
  // lists that the trusted proxies include, by id, and the two probe hosts. `lists` keeps the
  // lists other than cloudflare, so a save never drops them.
  type Value = { local: boolean; cloudflare: boolean; custom: string[]; lists: number[]; v4: string; v6: string };
  const split = (v: unknown, t: TrustedProxyLists, probes: unknown): Value => {
    const xs = Array.isArray(v) ? v.map(String) : [];
    const ids = t.lists.map((l) => l.id);
    const ps = Array.isArray(probes) ? probes.map(String) : [];
    return {
      local: xs.includes("private"),
      cloudflare: ids.includes(cloudflareID),
      custom: xs.filter((x) => x !== "private" && !x.startsWith("list:")),
      lists: ids.filter((id) => id !== cloudflareID),
      v4: ps[0] ?? "",
      v6: ps[1] ?? "",
    };
  };
  const probeHosts = (v: Value): string[] => (v.v4.trim() || v.v6.trim() ? [v.v4.trim(), v.v6.trim()] : []);
  const literals = (v: Value): string[] => [...(v.local ? ["private"] : []), ...v.custom];
  const listIDs = (v: Value): number[] => [...(v.cloudflare && cloudflareID ? [cloudflareID] : []), ...v.lists];
  const listName = (id: number) => trusted?.data?.lists.find((l) => l.id === id)?.name ?? ipLists?.data?.find((l) => l.id === id)?.name ?? String(id);
  const same = <T,>(a: T[], b: T[]) => a.length === b.length && a.every((x, i) => x === b[i]);

  let draft = $state<Draft<Value> | null>(null);
  $effect(() => {
    const v = setting?.value;
    const t = trusted?.data;
    const loaded = !!ipLists?.data;
    if (setting && t && loaded) untrack(() => (draft = new Draft(split(v, t, probeSetting?.value))));
  });

  // "Specific addresses" opens when it holds addresses, or when the user ticks it.
  let customOpen = $state(false);
  const showCustom = $derived(customOpen || (draft?.value.custom.length ?? 0) > 0 || (draft?.value.lists.length ?? 0) > 0);
  function setCustom(on: boolean) {
    customOpen = on;
    if (!on && draft) {
      draft.value.custom = [];
      draft.value.lists = [];
    }
  }

  const addCustom = (r: string[]) => {
    if (draft) draft.value.custom = [...draft.value.custom, ...r.filter((x) => !draft!.value.custom.includes(x))];
  };
  function trust(c: ProxyCandidate) {
    if (!draft) return;
    customOpen = true;
    addCustom([c.address]);
  }

  // isPrivate reports whether an address or range is in the ranges of "private" (loopback,
  // RFC 1918, ULA, link-local), as internal/netrules has them: a Docker gateway such as 172.19.0.1
  // is on this machine, not somewhere else.
  function isPrivate(entry: string): boolean {
    const a = entry.split("/")[0].toLowerCase();
    const v4 = a.split(".").map(Number);
    if (v4.length === 4 && v4.every((n) => Number.isInteger(n) && n >= 0 && n <= 255)) {
      const [x, y] = v4;
      return x === 127 || x === 10 || (x === 172 && y >= 16 && y <= 31) || (x === 192 && y === 168) || (x === 169 && y === 254);
    }
    return a === "::1" || /^f[cd][0-9a-f]{0,2}:/.test(a) || /^fe[89ab][0-9a-f]?:/.test(a);
  }

  // The custom entries as cells: addresses, then other network lists.
  type Entry = { value: string; label: string; list: number; where: string };
  const entries = $derived<Entry[]>(
    draft
      ? [
          ...draft.value.custom.map((a) => ({ value: a, label: a, list: 0, where: isPrivate(a) ? "This machine or your network" : "" })),
          ...draft.value.lists.map((id) => ({ value: "list:" + id, label: listName(id), list: id, where: "Network list" })),
        ]
      : [],
  );
  const entrySource = { get items() { return entries; }, loading: false, error: "" };
  function removeEntry(e: Entry) {
    if (!draft) return;
    if (e.list) draft.value.lists = draft.value.lists.filter((id) => id !== e.list);
    else draft.value.custom = draft.value.custom.filter((a) => a !== e.value);
  }

  const detected = $derived(candidates?.data ?? []);

  // --- save: asks first, because every address rule and Activity depend on it ---
  let confirmOpen = $state(false);
  const changes = $derived.by(() => {
    if (!draft) return [];
    const v = draft.value;
    const was = draft.saved;
    const out: string[] = [];
    if (v.local !== was.local) out.push(v.local ? "Trusts a proxy on this machine or network" : "Stops trusting proxies on this machine or network");
    if (v.cloudflare !== was.cloudflare) out.push(v.cloudflare ? "Trusts Cloudflare" : "Stops trusting Cloudflare");
    const added = v.custom.filter((a) => !was.custom.includes(a));
    const removed = [...was.custom.filter((a) => !v.custom.includes(a)), ...was.lists.filter((id) => !v.lists.includes(id)).map(listName)];
    if (added.length) out.push(`Trusts ${added.join(", ")}`);
    if (removed.length) out.push(`Stops trusting ${removed.join(", ")}`);
    if (out.length) {
      if (literals(v).length === 0 && listIDs(v).length === 0 && !trusted?.data?.env_lists.length)
        out.push("Trusts no proxy: the server uses the address of the direct connection");
      out.push("Changes the visitor address that allowed networks, sign-in limits and Activity use");
    }
    const ps = probeHosts(v);
    if (!same(ps, probeHosts(was)))
      out.push(ps.length ? `The server answers whoami on ${ps[0]} and ${ps[1]}, so you can add both addresses of your network with Add my address` : "With Add my address, you add only the address of the page's own connection");
    return out;
  });

  async function save() {
    if (!draft) return;
    const v = draft.value;
    try {
      if (!same(literals(v), literals(draft.saved))) await api.settings.patch({ trusted_proxies: literals(v) });
      if (!same(listIDs(v), listIDs(draft.saved))) await api.trustedProxies.set(listIDs(v));
      if (!same(probeHosts(v), probeHosts(draft.saved))) await api.settings.patch({ "network.probe_hosts": probeHosts(v) });
    } catch (e) {
      const f = e instanceof ApiError ? (e.fields?.trusted_proxies ?? e.fields?.["network.probe_hosts"]) : undefined;
      throw new Error(f ?? errorMessage(e));
    }
    draft.commit();
    customOpen = false;
    toast.success("Saved the network settings");
    trusted?.reload();
    candidates?.reload();
  }

  const host = $derived.by(() => {
    try {
      return new URL(baseURL).host || "repo.example.com";
    } catch {
      return "repo.example.com";
    }
  });
  const caddyfile = $derived(`${host} {\n\treverse_proxy localhost:8080\n}`);
</script>

<PageHeader title="Network and proxy" description="Reverse proxy trust, visitor address probes, TLS certificates and direct upload endpoints." />

{#if tabs.length > 1}
  <TabNav label="Network and proxy" items={tabs} />
{/if}

{#if tab === "tls"}
  {#if settings.loading && !settings.data}
    <Loading rows={6} />
  {:else if settings.error && !settings.data}
    <ErrorState error={settings.error} onRetry={settings.reload} />
  {:else if tlsSettings.length === 0}
    <CompactEmpty icon={LockIcon} text="No TLS or direct upload settings are available." />
  {:else}
    <FormPage>
      <SettingsGroupForm settings={tlsSettings} label="TLS and direct upload settings" sections={tlsSections} onSaved={savedTLS} />
    </FormPage>
  {/if}
{:else if (settings.loading && !settings.data) || (trusted && trusted.loading && !trusted.data) || (ipLists && ipLists.loading && !ipLists.data)}
  <Loading rows={6} />
{:else if settings.error && !settings.data}
  <ErrorState error={settings.error} onRetry={settings.reload} />
{:else if trusted && trusted.error && !trusted.data}
  <ErrorState error={trusted.error} onRetry={trusted.reload} />
{:else if ipLists && ipLists.error && !ipLists.data}
  <ErrorState error={ipLists.error} onRetry={ipLists.reload} />
{:else if !setting || !draft}
  <ErrorState error="The server sent no trusted proxies setting." onRetry={settings.reload} />
{:else}
  {@const v = draft.value}
  <FormPage>
    {#if detected.length && candidates}
      <FormSection title="Detected proxies" description="These addresses sent forwarded headers, but the server does not trust them. Trust one only if it is your proxy.">
        <ItemList source={listOf(candidates)} caption="Detected proxies" key={(c) => c.address}>
          {#snippet title(c)}<span class="tabular-nums">{c.address}</span>{/snippet}
          {#snippet meta(c)}{c.header} · {count(c.count, "request", "requests")} · last seen <RelativeTime at={c.last_seen} />{/snippet}
          {#snippet trailing(c)}
            {@const added = v.custom.includes(c.address)}
            <CopyButton value={c.address} label="Copy {c.address}" />
            {#if locked}
              <span class="text-meta text-muted-foreground">Add it to {setting.env}</span>
            {:else}
              <Button variant="outline" size="sm" disabled={added} onclick={() => trust(c)}>{added ? "Added" : "Trust"}</Button>
            {/if}
          {/snippet}
        </ItemList>
      </FormSection>
    {/if}

    <FormSection
      title="Where your proxy is"
      description="The server believes a forwarded address only from the proxies chosen here, because anyone else could send a false one."
    >
      {#snippet actions()}
        {#if locked}<StatusBadge title="Remove the environment variable {setting.env} to change this here.">Set by {setting.env}</StatusBadge>{/if}
      {/snippet}
      <div class="flex flex-col gap-1">
        <OptionRow
          id="{id}-local"
          label="On this machine or in my network"
          description="Choose this for Caddy or nginx on the same machine or in a private network: 127.0.0.1, 10.x.x.x, 172.16.x.x to 172.31.x.x, 192.168.x.x and the IPv6 equivalents."
        >
          {#snippet control()}<Checkbox id="{id}-local" checked={v.local} disabled={locked} onCheckedChange={(c) => (v.local = c === true)} />{/snippet}
          <LearnMore label="When not to choose this">
            Choose it only when nobody can reach the server's port without the proxy. With Docker port publishing or rootless Podman, every
            outside connection looks private: trust the proxy's own address under Specific addresses instead.
          </LearnMore>
        </OptionRow>
        <OptionRow
          id="{id}-cf"
          label="Cloudflare"
          description="The server trusts the addresses that Cloudflare publishes, and gets them again every day. It reads the visitor's address from the header that Cloudflare adds, also when a trusted proxy sits behind Cloudflare."
        >
          {#snippet control()}<Checkbox
              id="{id}-cf"
              checked={v.cloudflare || envCloudflare}
              disabled={envCloudflare || !cloudflareID}
              onCheckedChange={(c) => (v.cloudflare = c === true)}
            />{/snippet}
          {#if envCloudflare}<p class="text-meta text-muted-foreground">Set by TR_TRUSTED_PROXIES.</p>{/if}
        </OptionRow>
        <OptionRow
          id="{id}-custom"
          label="Specific addresses"
          description="Choose this to trust only the addresses you list: the address your proxy's connections come from, such as the Docker gateway of this machine, or a load balancer."
        >
          {#snippet control()}<Checkbox id="{id}-custom" checked={showCustom} disabled={locked} onCheckedChange={(c) => setCustom(c === true)} />{/snippet}
        </OptionRow>
      </div>

      {#if showCustom}
        <div class="mt-6 flex flex-col gap-6">
          <RangeGrid
            source={entrySource}
            caption="Other trusted proxies"
            key={(e) => e.value}
            text={(e) => e.label}
            copy={(e) => (e.list ? undefined : e.value)}
            onremove={locked ? undefined : removeEntry}
            wide={entries.some((e) => e.where)}
          >
            {#snippet leading(e)}{#if e.list}<ListIcon class="size-4" />{/if}{/snippet}
            {#snippet note(e)}{#if e.where}<span class="block truncate">{e.where}</span>{/if}{/snippet}
            {#snippet empty()}
              <CompactEmpty icon={WaypointsIcon} title="Specific addresses" state="None yet" text="Paste the addresses of your proxies below." />
            {/snippet}
          </RangeGrid>
          {#if !locked}<RangePaste id="{id}-paste" label="Add proxy addresses" onAdd={addCustom} />{/if}
        </div>
      {/if}
    </FormSection>

    {#if probeSetting}
      {@const probesLocked = !!probeSetting.locked}
      <FormSection
        title="Address probe hosts"
        description="A browser reaches the server over IPv4 or IPv6, so the server sees one of its addresses. To add both with Add my address on a repository's Access tab, name a host of this server with only an A record and one with only an AAAA record, both through the same proxy."
      >
        {#snippet actions()}
          {#if probesLocked}<StatusBadge title="Remove the environment variable {probeSetting.env} to change this here.">Set by {probeSetting.env}</StatusBadge>{/if}
        {/snippet}
        <div class="grid gap-4 sm:grid-cols-2">
          <div class="flex flex-col gap-2">
            <Label for="{id}-v4">IPv4-only host</Label>
            <Input id="{id}-v4" placeholder="v4.{host}" disabled={probesLocked} bind:value={v.v4} />
          </div>
          <div class="flex flex-col gap-2">
            <Label for="{id}-v6">IPv6-only host</Label>
            <Input id="{id}-v6" placeholder="v6.{host}" disabled={probesLocked} bind:value={v.v6} />
          </div>
        </div>
      </FormSection>
    {/if}

    <FormSection
      title="Caddy"
      description="We recommend Caddy: it gets HTTPS certificates by itself and sends X-Forwarded-For without more settings. On this machine, this Caddyfile is all it needs."
    >
      <CodeBlock title="Caddyfile" code={caddyfile} />

    </FormSection>
  </FormPage>

  <SaveBar count={draft.count} onDiscard={() => { draft?.reset(); customOpen = false; }} onSave={() => (confirmOpen = true)} />

  <ConfirmDialog bind:open={confirmOpen} title="Save the network settings?" confirmLabel="Save changes" {changes} onConfirm={save} />
{/if}
