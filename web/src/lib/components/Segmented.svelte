<!--
  The one switch: a choice of two to four short options as one segmented control (a radio group).
  Every switch of the UI is this, or `Tabs` (lib/components/ui/tabs) where each option shows its
  own panel (the tools of SnippetTabs), which has the same look; never build one by hand. The
  raised fill glides to the chosen option (slidingFill). Arrow keys move.

  It fills its cell; `compact` makes it as wide as its labels and 32px tall (the header of a code
  block), `fit` as wide as its labels at the full height (a toolbar). An option may carry an
  `icon`; `iconsOnPhone` hides the labels under 640px and keeps them as the options' names.

    <Segmented bind:value={mode} label="Version" options={[{ value: "pinned", label: "1.4.2" }, { value: "latest", label: "Always the newest" }]} />
-->
<script lang="ts" generics="V extends string">
  import type { Component } from "svelte";
  import { cn } from "$lib/utils";
  import { slidingFill } from "$lib/fill";

  let {
    value = $bindable(),
    options,
    label,
    compact = false,
    fit = false,
    iconsOnPhone = false,
  }: {
    value: V;
    options: { value: V; label: string; title?: string; icon?: Component<{ class?: string }> }[];
    /** Accessible name of the group. */
    label: string;
    /** As wide as the labels and 32px tall. */
    compact?: boolean;
    /** As wide as the labels, at the full height. */
    fit?: boolean;
    /** Under 640px only the icons show; the labels stay the options' names. */
    iconsOnPhone?: boolean;
  } = $props();

  let buttons = $state<HTMLButtonElement[]>([]);

  function onkeydown(e: KeyboardEvent, i: number) {
    const step = e.key === "ArrowRight" || e.key === "ArrowDown" ? 1 : e.key === "ArrowLeft" || e.key === "ArrowUp" ? -1 : 0;
    if (!step) return;
    e.preventDefault();
    const next = (i + step + options.length) % options.length;
    value = options[next].value;
    buttons[next]?.focus();
  }
</script>

<div
  role="radiogroup"
  aria-label={label}
  data-slot="segmented"
  use:slidingFill
  class={cn(
    "relative flex shrink-0 items-center gap-0.5 rounded-lg bg-muted p-0.5",
    compact ? "h-8 w-fit max-w-full" : fit ? "inline-flex h-9 w-fit max-w-full" : "h-9 w-full",
  )}
>
  {#each options as o, i (o.value)}
    {@const on = o.value === value}
    <button
      bind:this={buttons[i]}
      type="button"
      role="radio"
      aria-checked={on}
      aria-label={iconsOnPhone ? o.label : undefined}
      title={o.title ?? (iconsOnPhone ? o.label : undefined)}
      tabindex={on ? 0 : -1}
      onclick={() => (value = o.value)}
      onkeydown={(e) => onkeydown(e, i)}
      class={cn(
        "flex min-w-0 items-center justify-center gap-1.5 rounded-lg px-2.5 text-sm font-medium outline-none transition-[color,background-color,box-shadow] focus-visible:ring-[3px] focus-visible:ring-ring/50 [&_svg]:size-4 [&_svg]:shrink-0",
        compact ? "h-7" : "h-8",
        !compact && !fit && "flex-1",
        on ? "bg-background text-foreground shadow-sm ring-1 ring-border" : "text-muted-foreground hover:text-foreground",
      )}
    >
      {#if o.icon}<o.icon />{/if}
      <span class={cn("truncate", iconsOnPhone && o.icon && "max-sm:hidden")}>{o.label}</span>
    </button>
  {/each}
</div>
