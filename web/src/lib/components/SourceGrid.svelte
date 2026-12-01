<!--
  A CardGrid over a source (a Keyset, or listOf(resource)), with the states of DataTable and
  ItemList: three cards in skeleton (the bars after 200 ms; a reload keeps the current cards), an
  error with Try again, `empty` (a CompactEmpty) in a card in place of an empty grid (the grid sits in a `plain` Section, so the card is the surface the empty state needs), and "Load more" for a
  Keyset. `card` renders one ItemCard.

    <SourceGrid source={listOf(keys)} label="Signing keys" key={(k) => k.name}>
      {#snippet card(k)}<ItemCard title={k.name}>...</ItemCard>{/snippet}
      {#snippet empty()}<CompactEmpty icon={KeyRoundIcon} title="Signing keys" state="None yet" text="..." />{/snippet}
    </SourceGrid>
-->
<script lang="ts" generics="T, K extends string | number">
  import type { Snippet } from "svelte";
  import * as Card from "$lib/components/ui/card";
  import CardGrid from "./CardGrid.svelte";
  import Skeleton from "./Skeleton.svelte";
  import { Delayed, SKELETON_DELAY, skeletonWidths } from "$lib/delay.svelte";
  import SourceError from "./SourceError.svelte";
  import SourceMore from "./SourceMore.svelte";
  import type { TableSource } from "$lib/load.svelte";

  let {
    source,
    label,
    key,
    max,
    card,
    empty,
    emptyText = "Nothing here yet.",
    class: className,
  }: {
    source: TableSource<T>;
    /** Accessible name of the grid. */
    label: string;
    key: (item: T) => K;
    /** The most columns on a wide screen. */
    max?: number;
    /** One card: an ItemCard. */
    card: Snippet<[T]>;
    /** Shown in place of the grid when it has no items: a CompactEmpty. */
    empty?: Snippet;
    emptyText?: string;
    class?: string;
  } = $props();

  const skeleton = new Delayed(SKELETON_DELAY);
</script>

{#if source.loading && source.items.length === 0}
  <div role="status">
    <span class="sr-only">Loading</span>
    <CardGrid {max} class={className}>
      {#each { length: 3 }, i (i)}
        <!-- An ItemCard in skeleton: the icon and the title, then two fact lines. -->
        <div aria-hidden="true" class="flex min-w-0 flex-col gap-3 rounded-lg bg-card p-5 ring-1 ring-foreground/10">
          <div class={["flex flex-col gap-3 transition-opacity duration-300", !skeleton.on && "opacity-0"]}>
            <div class="flex items-center gap-3">
              <Skeleton class="size-5 shrink-0 rounded-md" />
              <Skeleton width={skeletonWidths[i % skeletonWidths.length]} />
            </div>
            <div class="flex flex-col gap-2 py-0.5">
              <Skeleton class="h-2.5" width="80%" />
              <Skeleton class="h-2.5" width={skeletonWidths[(i + 3) % skeletonWidths.length]} />
            </div>
          </div>
        </div>
      {/each}
    </CardGrid>
  </div>
{:else if source.error && source.items.length === 0}
  <div class="py-4"><SourceError {source} /></div>
{:else if source.items.length === 0}
  <!-- No cards to show: the empty state sits in the card a Section would give it. -->
  <Card.Root class="max-sm:[--card-spacing:--spacing(5)]">
    <Card.Content><div data-slot="table-empty">{#if empty}{@render empty()}{:else}<p class="text-body text-muted-foreground">{emptyText}</p>{/if}</div></Card.Content>
  </Card.Root>
{:else}
  <CardGrid {label} {max} class={className}>
    {#each source.items as item (key(item))}{@render card(item)}{/each}
  </CardGrid>
{/if}

<SourceMore {source} />
