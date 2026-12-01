<!--
  The one loading state (principle 11). The page around it shows whole (Reveal), so this is what a
  part shows while its data is still on its way: nothing for the first 200 ms, so a fast answer
  never flashes, then a skeleton in the space the content will take: `rows` lines of `--row`
  each (48px on Browse, 44px in Settings), so nothing jumps when the content comes. DataTable,
  ItemList and SourceGrid draw their own skeleton in the shape of their rows. `inline` is one line
  in a form, a dialog or a row: a quiet spinner and "Loading", after 300 ms.

    {#if repo.loading && !repo.data}<Loading rows={5} />{:else if repo.error}...{/if}

  Keep the previous content on screen while it reloads: test `loading && !data`, never `loading`
  alone.
-->
<script lang="ts">
  import { untrack } from "svelte";
  import { Spinner } from "$lib/components/ui/spinner";
  import { Delayed, SKELETON_DELAY, skeletonWidths } from "$lib/delay.svelte";
  import { cn } from "$lib/utils";
  import Skeleton from "./Skeleton.svelte";

  let {
    rows = 4,
    inline = false,
    label = "Loading",
    class: className,
  }: {
    /** The height to reserve, in table rows. */
    rows?: number;
    /** One line, at the start of the column. */
    inline?: boolean;
    label?: string;
    class?: string;
  } = $props();

  // `inline` does not change in the life of one Loading.
  const shown = new Delayed(untrack(() => (inline ? 300 : SKELETON_DELAY)));
</script>

{#if inline}
  <div role="status" class={cn("flex min-h-9 items-center", className)}>
    {#if shown.on}
      <span class="flex items-center gap-2 text-meta text-muted-foreground animate-in fade-in duration-200">
        <Spinner class="size-4" />{label}
      </span>
    {:else}
      <span class="sr-only">{label}</span>
    {/if}
  </div>
{:else}
  <div role="status" class={cn("flex flex-col", className)} style="min-height: calc({rows} * var(--row))">
    <span class="sr-only">{label}</span>
    {#if shown.on}
      <div class="flex flex-col animate-in fade-in duration-300">
        {#each { length: rows }, i (i)}
          <div class="flex h-row items-center px-3">
            <Skeleton width="min({skeletonWidths[i % skeletonWidths.length]}, {i === 0 ? 14 : 28}rem)" />
          </div>
        {/each}
      </div>
    {/if}
  </div>
{/if}
