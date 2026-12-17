<!--
  The Overview card of a repository's cache times: how long browsers, proxies and edge delivery
  reuse copies of its public files (the repo field cache, {fresh, stale, fixed}, each optional).
  An empty field uses the server's time (the settings cache.* on Settings › General), which the
  field's fallback line names for someone who can read the general settings. The times edit in the
  Overview's draft (`times`) and save from its save bar: cacheField turns them into the field's
  value, cacheForm a saved value back into the form.
-->
<script lang="ts" module>
  import { DURATION_UNITS, splitDuration, type Parts } from "$lib/units";

  export type CacheForm = { fresh: Parts; stale: Parts; fixed: Parts };
  type Key = keyof CacheForm;
  const keys: Key[] = ["fresh", "stale", "fixed"];

  const empty = (): Parts => ({ num: "", unit: "m" });

  /** The form of a saved value of the field cache (undefined or null: no time of its own). */
  export function cacheForm(saved: unknown): CacheForm {
    const v = (saved ?? {}) as Partial<Record<Key, string>>;
    const part = (k: Key) => (typeof v[k] === "string" ? splitDuration(v[k]) : empty());
    return { fresh: part("fresh"), stale: part("stale"), fixed: part("fixed") };
  }

  /** Whole seconds of a part, 0 or more; undefined for an empty field; null when it is no such time. */
  function seconds(p: Parts): number | undefined | null {
    if (!p.num.trim()) return undefined;
    const n = Number(p.num) * (DURATION_UNITS.find((u) => u.value === p.unit)?.factor ?? NaN);
    const whole = Math.round(n);
    return Number.isFinite(n) && n >= 0 && Math.abs(n - whole) < 1e-6 ? whole : null;
  }

  /** The error of a field, or "". */
  export function cacheError(p: Parts): string {
    return seconds(p) === null ? "Enter a time of 0 or more in whole seconds, or leave it empty." : "";
  }

  /** The value of the field cache for the form: the times that are set, as "<seconds>s". */
  export function cacheField(f: CacheForm): Record<string, string> {
    const out: Record<string, string> = {};
    for (const k of keys) {
      const s = seconds(f[k]);
      if (s === null) throw new Error(cacheError(f[k]));
      if (s !== undefined) out[k] = `${s}s`;
    }
    return out;
  }
</script>

<script lang="ts">
  import { api } from "$lib/api";
  import { Resource } from "$lib/load.svelte";
  import { auth } from "$lib/auth.svelte";
  import FormSection from "$lib/components/FormSection.svelte";
  import FormGrid from "$lib/components/FormGrid.svelte";
  import FormRow from "$lib/components/FormRow.svelte";
  import UnitInput from "$lib/components/UnitInput.svelte";

  let { times = $bindable() }: { times: CacheForm } = $props();

  const id = $props.id();
  // The server's times show only to someone who can read the general settings.
  const settings = auth.can("settings.general") ? new Resource(() => api.settings.get()) : null;
  const serverTime = (k: Key) =>
    settings?.data?.groups.flatMap((g) => g.settings).find((s) => s.key === `cache.${k}`)?.display;
  const fallback = (k: Key) => `Default: ${serverTime(k) ?? "the server's time"}`;

  const rows: { key: Key; label: string; help: string }[] = [
    { key: "fresh", label: "Changing files stay fresh for", help: "Copies of a file that uploads can replace are reused this long without asking the server." },
    { key: "stale", label: "Then serve the old copy for", help: "After that, the old copy still answers this long while a new one is fetched." },
    { key: "fixed", label: "Files that never change stay fresh for", help: "Copies of a file that no upload can replace are reused this long." },
  ];
</script>

<FormSection title="Caching" description="How long browsers, proxies and edge delivery reuse copies of the files while the repository is public. 0 asks the server every time.">
  <FormGrid>
    {#each rows as r (r.key)}
      {@const error = cacheError(times[r.key])}
      <FormRow label={r.label} for="{id}-{r.key}" help={r.help} fallback={fallback(r.key)} error={error || undefined}>
        <UnitInput
          id="{id}-{r.key}"
          bind:num={times[r.key].num}
          bind:unit={times[r.key].unit}
          units={DURATION_UNITS}
          label={r.label}
          invalid={!!error}
          describedby="{id}-{r.key}-help"
        />
      </FormRow>
    {/each}
  </FormGrid>
</FormSection>
