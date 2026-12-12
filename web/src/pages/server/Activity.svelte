<!--
  Activity: what happened on the server, newest first, plus retention settings.
  - Events (activity.read): the audit log, filtered by area/action, repository, person and time.
  - Publish tokens (activity.read, ?view=publishing): every publish token issued on the server.
  - Retention (settings.general, ?view=retention): how long audit events and download stats are kept.
  Tabs show according to the caller's permissions, defaulting to the first visible tab.
-->
<script lang="ts">
  import { untrack, type Component } from "svelte";
  import type { PageProps } from "$lib/router.svelte";
  import { href, navigate, router } from "$lib/router.svelte";
  import { auth } from "$lib/auth.svelte";
  import { api, type AuditEvent, type Settings, type SettingsMoveStarted } from "$lib/api";
  import { Keyset, RepoFormats, Resource } from "$lib/load.svelte";
  import { formatDateTime } from "$lib/format";
  import { subsystems } from "$lib/permissions";
  import { navPlace, pages } from "../../modules";
  import EventRow from "./activity/EventRow.svelte";
  import { subjectParts } from "./ci/presets";
  import WorkflowIcon from "@lucide/svelte/icons/workflow";
  import LaptopIcon from "@lucide/svelte/icons/laptop";
  import FunnelXIcon from "@lucide/svelte/icons/funnel-x";
  import * as Select from "$lib/components/ui/select";
  import { Button } from "$lib/components/ui/button";
  import PageHeader from "$lib/components/PageHeader.svelte";
  import TabNav from "$lib/components/TabNav.svelte";
  import Section from "$lib/components/Section.svelte";
  import FormPage from "$lib/components/FormPage.svelte";
  import SettingsGroupForm from "$lib/components/SettingsGroupForm.svelte";
  import ErrorState from "$lib/components/ErrorState.svelte";
  import Toolbar from "$lib/components/Toolbar.svelte";
  import ItemList from "$lib/components/ItemList.svelte";
  import CompactEmpty from "$lib/components/CompactEmpty.svelte";
  import StatusBadge from "$lib/components/StatusBadge.svelte";
  import RelativeTime from "$lib/components/RelativeTime.svelte";
  import UserAvatar from "$lib/components/UserAvatar.svelte";
  import FormatIcon from "$lib/components/FormatIcon.svelte";
  import RepoPicker from "$lib/components/RepoPicker.svelte";
  import PersonPicker from "$lib/components/PersonPicker.svelte";
  import { Input } from "$lib/components/ui/input";
  import { bounds, dayValue, parseWhen, rangeLabel, ranges, type When } from "./activity/range";
  import CalendarIcon from "@lucide/svelte/icons/calendar";
  import FilterChip from "$lib/components/FilterChip.svelte";
  import Loading from "$lib/components/Loading.svelte";
  import SourceError from "$lib/components/SourceError.svelte";
  import SourceMore from "$lib/components/SourceMore.svelte";
  import HistoryIcon from "@lucide/svelte/icons/history";
  import UploadIcon from "@lucide/svelte/icons/upload";
  import ClockIcon from "@lucide/svelte/icons/clock";

  let { query }: PageProps = $props();

  const canRead = $derived(auth.can("activity.read"));
  const canGeneral = $derived(auth.can("settings.general"));

  type Area = { id: string; label: string; icon?: Component<{ class?: string }>; actions: { id: string; label: string }[] };

  // The icon of an area: the sidebar icon over the Settings page that one of its permissions
  // opens; an area of repository permissions takes the one over a repository's settings.
  function iconOf(perms: string[], scope: string): Area["icon"] {
    const page =
      pages.find((p) => p.layout === "settings" && ((typeof p.access === "string" && perms.includes(p.access)) || (scope === "repo" && p.access === "repo"))) ??
      pages.find((p) => p.layout === "settings" && typeof p.access === "object" && !Array.isArray(p.access) && perms.includes(p.access.any[0]));
    return page ? navPlace(page.path)?.item.nav?.icon : undefined;
  }

  // The actions that the modules register (GET /api/audit/actions), grouped by the permission
  // subsystem they belong to, in registry order.
  const actions = auth.can("activity.read") ? new Resource(() => api.auditActions()) : null;
  const areas = $derived.by(() => {
    const out: Area[] = [];
    for (const sub of subsystems()) {
      const list = (actions?.data ?? []).filter((a) => a.subsystem === sub.id);
      if (list.length) out.push({ id: sub.id, label: sub.label, icon: iconOf(sub.permissions.map((p) => p.id), sub.scope), actions: list });
    }
    return out;
  });
  const byId = $derived(new Map((actions?.data ?? []).map((a) => [a.id, a])));
  const actionOf = (a: string) => byId.get(a);
  const actionText = (a: string) => actionOf(a)?.label ?? a;
  const areaOfAction = (a: string) => areas.find((x) => x.actions.some((y) => y.id === a));

  const view = $derived.by((): "events" | "publishing" | "retention" => {
    const raw = query.get("view");
    if (raw === "retention" && canGeneral) return "retention";
    if (raw === "publishing" && canRead) return "publishing";
    return canRead ? "events" : "retention";
  });
  // The repository and the person filter both log views; the others only the events.
  const onEvents = $derived(view === "events");
  const action = $derived(onEvents ? (query.get("action") ?? "") : "");
  const repo = $derived(view !== "retention" ? (query.get("repo") ?? "") : "");
  const area = $derived(onEvents ? (areas.find((a) => a.id === query.get("area")) ?? (action ? areaOfAction(action) : undefined)) : undefined);
  const actor = $derived(view !== "retention" ? (query.get("actor") ?? "") : "");
  const when = $derived(onEvents ? parseWhen(query.get("when")) : "");
  const from = $derived(when === "custom" ? (query.get("from") ?? "") : "");
  const to = $derived(when === "custom" ? (query.get("to") ?? "") : "");
  const filtered = $derived(action !== "" || repo !== "" || actor !== "" || when !== "");

  // The format icons of the repositories the events and the filter name, read for those names only.
  const repoFormats = new RepoFormats();
  const formatOf = (name: string) => repoFormats.format(name);

  const events = auth.can("activity.read")
    ? new Keyset((p) =>
        api.audit({ action: action || undefined, repo: repo || undefined, actor: actor || undefined, ...bounds(when, from, to), ...p }),
      )
    : null;
  const sessions = auth.can("activity.read")
    ? new Keyset((p) => api.publish.log({ repo: repo || undefined, user: actor || undefined, ...p }))
    : null;
  $effect(() => {
    if (!events || !sessions) return;
    repoFormats.want([repo, ...events.items.map((e) => e.repo ?? ""), ...sessions.items.map((s) => s.repo)]);
  });

  // Retention settings (page "/settings/activity").
  const settings = auth.can("settings.general") ? new Resource(() => api.settings.get()) : null;
  const retentionGroups = $derived(
    (settings?.data?.groups ?? []).filter((g) => g.page === "/settings/activity" && g.settings.length > 0),
  );
  const retentionSettings = $derived(retentionGroups.flatMap((g) => g.settings));
  const retentionSections = $derived(retentionGroups.map((g) => ({ title: g.label, keys: g.settings.map((s) => s.key) })));
  function savedRetention(result: Settings | SettingsMoveStarted) {
    if (!settings) return;
    if ("groups" in result) settings.data = result;
    else settings.reload();
  }

  // A filter change loads the first page again; the first run is the page's own load.
  let first = true;
  $effect(() => {
    void action;
    void repo;
    void actor;
    void when;
    void from;
    void to;
    if (first) {
      first = false;
      return;
    }
    if (events) untrack(() => events.reload());
  });
  let firstSessions = true;
  $effect(() => {
    void repo;
    void actor;
    if (firstSessions) {
      firstSessions = false;
      return;
    }
    if (sessions) untrack(() => sessions.reload());
  });

  type Filters = { area?: string; action?: string; repo?: string; actor?: string; when?: When; from?: string; to?: string };
  function setFilter(next: Filters) {
    const ar = next.area ?? area?.id ?? "";
    const a = next.action ?? action;
    const r = next.repo ?? repo;
    const who = next.actor ?? actor;
    const w = next.when ?? when;
    const f = w === "custom" ? (next.from ?? from) : "";
    const t = w === "custom" ? (next.to ?? to) : "";
    navigate(router.path, {
      query: {
        view: onEvents ? undefined : view,
        area: ar || undefined,
        action: a || undefined,
        repo: r || undefined,
        actor: who || undefined,
        when: w || undefined,
        from: f || undefined,
        to: t || undefined,
      },
      replace: true,
    });
  }
  // Custom starts with the last 7 days, so the two days show what it means.
  function pickWhen(v: string) {
    const w = v === "any" ? "" : parseWhen(v);
    if (w === "custom" && when !== "custom") {
      const today = new Date();
      setFilter({ when: w, from: dayValue(new Date(today.getFullYear(), today.getMonth(), today.getDate() - 6)), to: dayValue(today) });
    } else setFilter({ when: w });
  }
  const clear = () => navigate(router.path, { query: { view: onEvents ? undefined : view }, replace: true });
  // A quick filter of an open event; a kind of event also picks its area.
  function quickFilter(f: { actor?: string; repo?: string; action?: string }) {
    setFilter(f.action ? { ...f, area: areaOfAction(f.action)?.id ?? "" } : f);
  }

  // The one event whose details are open.
  let openId = $state<number | null>(null);

  // The events by the day they happened on, in the reader's time zone.
  const dayKey = (iso: string) => {
    const d = new Date(iso);
    return `${d.getFullYear()}-${d.getMonth()}-${d.getDate()}`;
  };
  const weekday = new Intl.DateTimeFormat(undefined, { weekday: "long", day: "numeric", month: "long" });
  const withYear = new Intl.DateTimeFormat(undefined, { weekday: "long", day: "numeric", month: "long", year: "numeric" });
  function dayLabel(iso: string): string {
    const d = new Date(iso);
    const today = new Date();
    const yesterday = new Date(today.getFullYear(), today.getMonth(), today.getDate() - 1);
    if (dayKey(iso) === dayKey(today.toISOString())) return "Today";
    if (dayKey(iso) === dayKey(yesterday.toISOString())) return "Yesterday";
    return (d.getFullYear() === today.getFullYear() ? weekday : withYear).format(d);
  }
  const days = $derived.by(() => {
    const out: { key: string; label: string; items: AuditEvent[] }[] = [];
    for (const e of events?.items ?? []) {
      const k = dayKey(e.at);
      let day = out[out.length - 1];
      if (!day || day.key !== k) out.push((day = { key: k, label: dayLabel(e.at), items: [] }));
      day.items.push(e);
    }
    return out;
  });

  // The end of an open token: the time of day, with the date when it is not today.
  const timeOnly = new Intl.DateTimeFormat(undefined, { hour: "2-digit", minute: "2-digit" });
  const dayAndTime = new Intl.DateTimeFormat(undefined, { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
  const until = (iso: string) => (dayKey(iso) === dayKey(new Date().toISOString()) ? timeOnly : dayAndTime).format(new Date(iso));

  const tabs = $derived([
    ...(canRead
      ? [
          { label: "Events", href: href("/settings/activity", { repo, actor }), active: view === "events", icon: HistoryIcon },
          { label: "Publish tokens", href: href("/settings/activity", { view: "publishing", repo, actor }), active: view === "publishing", icon: UploadIcon },
        ]
      : []),
    ...(canGeneral ? [{ label: "Retention", href: href("/settings/activity", { view: "retention" }), active: view === "retention", icon: ClockIcon }] : []),
  ]);
</script>

<PageHeader title="Activity" description="Sign-ins, publishes, deletes and changes on this server, with who did them, from where and how long logs are kept." />

{#if tabs.length > 1}
  <TabNav label="Activity" items={tabs} />
{/if}

{#snippet areaIcon(a: Area | undefined)}{#if a?.icon}<a.icon class="size-4" />{/if}{/snippet}
{#snippet chosenArea()}{@render areaIcon(area)}{/snippet}
{#snippet repoIcon()}{#if formatOf(repo)}<FormatIcon format={formatOf(repo)} />{/if}{/snippet}
{#snippet actorIcon()}<UserAvatar name={actor} />{/snippet}
{#snippet calendarIcon()}<CalendarIcon class="size-4" />{/snippet}

{#if view === "retention"}
  {#if settings?.loading && !settings.data}
    <Loading rows={4} />
  {:else if settings?.error && !settings.data}
    <ErrorState error={settings.error} onRetry={settings.reload} />
  {:else if retentionSettings.length === 0}
    <CompactEmpty icon={ClockIcon} text="This server has no activity retention settings." />
  {:else}
    <FormPage>
      <SettingsGroupForm settings={retentionSettings} label="Retention settings" sections={retentionSections} onSaved={savedRetention} />
    </FormPage>
  {/if}
{:else if events && sessions}
<Section>
  <Toolbar>
    {#if onEvents}
      <Select.Root type="single" value={area?.id ?? "all"} onValueChange={(v) => setFilter({ area: v === "all" ? "" : v, action: "" })}>
        <Select.Trigger class="w-full sm:w-52" aria-label="Area" icon={area?.icon ? chosenArea : undefined}>
          <span class="truncate">{area?.label ?? "All areas"}</span>
        </Select.Trigger>
        <Select.Content>
          <Select.Item value="all" label="All areas" inset />
          {#each areas as a (a.id)}
            <Select.Item value={a.id} label={a.label}>
              {#snippet icon()}{@render areaIcon(a)}{/snippet}
            </Select.Item>
          {/each}
        </Select.Content>
      </Select.Root>
      {#if area}
        <Select.Root type="single" value={action || "any"} onValueChange={(v) => setFilter({ action: v === "any" ? "" : v })}>
          <Select.Trigger class="w-full sm:w-64" aria-label="What happened">
            <span class={["truncate", !action && "text-muted-foreground"]}>{action ? actionText(action) : "Choose what happened"}</span>
          </Select.Trigger>
          <Select.Content>
            {#each area.actions as a (a.id)}
              <Select.Item value={a.id} label={a.label} />
            {/each}
          </Select.Content>
        </Select.Root>
      {/if}
    {/if}
    <RepoPicker value={repo} format={formatOf(repo) || undefined} onchange={(r) => setFilter({ repo: r })} />
    <PersonPicker search={(q) => api.auditPeople(q)} value={actor} onchange={(a) => setFilter({ actor: a })} />
    {#if onEvents}
      <Select.Root type="single" value={when || "any"} onValueChange={pickWhen}>
        <Select.Trigger class="w-full sm:w-44" aria-label="When">
          <span class="truncate">{when ? (ranges.find((r) => r.value === when)?.label ?? "") : "Any time"}</span>
        </Select.Trigger>
        <Select.Content>
          <Select.Item value="any" label="Any time" />
          {#each ranges as r (r.value)}
            <Select.Item value={r.value} label={r.label} />
          {/each}
        </Select.Content>
      </Select.Root>
      {#if when === "custom"}
        <div class="flex items-center gap-2">
          <Input type="date" class="w-full sm:w-40" aria-label="From" value={from} max={to || undefined}
            onchange={(e) => setFilter({ from: e.currentTarget.value })} />
          <span class="text-meta" aria-hidden="true">to</span>
          <Input type="date" class="w-full sm:w-40" aria-label="To" value={to} min={from || undefined}
            onchange={(e) => setFilter({ to: e.currentTarget.value })} />
        </div>
      {/if}
    {/if}
  </Toolbar>

  {#if filtered}
    <div class="-mt-1 mb-(--toolbar-gap) flex flex-wrap items-center gap-2" aria-label="Filters">
      {#if action}
        <FilterChip kind="What" label={actionText(action)} onremove={() => setFilter({ action: "" })}>
          {#snippet icon()}{@render areaIcon(area)}{/snippet}
        </FilterChip>
      {/if}
      {#if repo}
        <FilterChip kind="Repository" label={repo} icon={formatOf(repo) ? repoIcon : undefined} onremove={() => setFilter({ repo: "" })} />
      {/if}
      {#if actor}
        <FilterChip kind="Who" label={actor} icon={actorIcon} onremove={() => setFilter({ actor: "" })} />
      {/if}
      {#if when}
        <FilterChip kind="When" label={rangeLabel(when, from, to)} icon={calendarIcon} onremove={() => setFilter({ when: "" })} />
      {/if}
      <Button variant="ghost" size="sm" onclick={clear}>Clear filters</Button>
    </div>
  {/if}

{#if view === "events"}
  {#if area && !action}
    <!-- The log filters by one action, so an area alone asks which one. -->
    <div class="flex flex-col gap-3">
      <p class="text-label">What happened in {area.label}?</p>
      <div class="flex flex-wrap gap-2">
        {#each area.actions as a (a.id)}
          <Button variant="outline" size="sm" onclick={() => setFilter({ action: a.id })}>{a.label}</Button>
        {/each}
      </div>
    </div>
  {:else if (events.loading && events.items.length === 0) || (actions?.loading && !actions.data)}
    <!-- The events wait for the actions too: their sentences and fields word them. -->
    <Loading rows={4} />
  {:else if events.error && events.items.length === 0}
    <SourceError source={events} />
  {:else if events.items.length === 0}
    {#if filtered}
      <CompactEmpty icon={FunnelXIcon} text="No event matches. Change or clear the filters to see more." />
    {:else}
      <CompactEmpty icon={HistoryIcon} text="None yet." />
    {/if}
  {:else}
    {#each days as day (day.key)}
      <section class="mt-6 first:mt-0" aria-label={day.label}>
        <h3 class="mb-1 text-xs font-medium text-muted-foreground">{day.label}</h3>
        <!-- The rows reach 12px into the card's padding, as an ItemList's do; the line next to a filled row hides. -->
        <ul
          aria-label="Events of {day.label}"
          class="-mx-3 [&>li:hover]:before:opacity-0 [&>li:hover+li]:before:opacity-0 [&>li[data-open]]:before:opacity-0 [&>li[data-open]+li]:before:opacity-0"
        >
          {#each day.items as e (e.id)}
            <EventRow
              event={e}
              action={actionOf(e.action)}
              open={openId === e.id}
              ontoggle={() => (openId = openId === e.id ? null : e.id)}
              {formatOf}
              filters={{ actor, repo, action }}
              onfilter={quickFilter}
            />
          {/each}
        </ul>
      </section>
    {/each}
    <SourceMore source={events} />
  {/if}
{:else}
  <ItemList source={sessions} caption="Publish tokens" key={(s) => s.id}>
    {#snippet leading(s)}
      {#if s.via === "oidc"}<span class="flex size-8 items-center justify-center"><WorkflowIcon class="size-5" /></span>
      {:else if s.via === "device"}<span class="flex size-8 items-center justify-center"><LaptopIcon class="size-5" /></span>
      {:else if s.username}<UserAvatar name={s.username} size="md" />
      {:else}<span class="flex size-8 items-center justify-center"><UploadIcon class="size-5" /></span>{/if}
    {/snippet}
    {#snippet title(s)}
      {#if s.via === "oidc"}{s.trust_name ?? "A deleted pipeline"}<span class="font-normal text-muted-foreground">{" (CI pipeline)"}</span>
      {:else if s.via === "device"}{s.username ?? "A deleted account"}<span class="font-normal text-muted-foreground">{" on "}</span>{s.device_name ?? "a deleted device"}
      {:else}{s.username ?? "A deleted account"}{/if}
    {/snippet}
    {#snippet meta(s)}
      <span class="inline-flex items-baseline gap-1"
        >{#if formatOf(s.repo)}<FormatIcon format={formatOf(s.repo)} class="size-3.5 self-center" />{/if}{s.repo}</span
      >{#if s.via === "oidc" && s.subject}<span aria-hidden="true">{" · "}</span><span title={s.subject}>{#each subjectParts(s.subject) as part, i (i)}{#if i}{" · "}{/if}{part}{/each}</span>{/if}
    {/snippet}
    {#snippet trailing(s)}
      <div class="flex flex-col items-end gap-0.5 text-right">
        {#if s.state === "open"}
          <StatusBadge tone="success" title={formatDateTime(s.expires_at)}>Active until {until(s.expires_at)}</StatusBadge>
        {:else if s.state === "expired"}
          <StatusBadge>Expired&nbsp;<RelativeTime at={s.expires_at} /></StatusBadge>
        {:else}
          <StatusBadge>Closed&nbsp;<RelativeTime at={s.closed_at ?? s.expires_at} /></StatusBadge>
        {/if}
        <span class="text-meta text-muted-foreground tabular-nums">Issued <RelativeTime at={s.created_at} /></span>
      </div>
    {/snippet}
    {#snippet empty()}
      {#if filtered}
        <CompactEmpty icon={FunnelXIcon} text="No publish token matches. Change or clear the filters to see more." />
      {:else}
        <CompactEmpty icon={UploadIcon} text="None yet." />
      {/if}
    {/snippet}
  </ItemList>
{/if}
</Section>
{/if}
