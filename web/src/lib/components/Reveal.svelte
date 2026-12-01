<!--
  Shows its content whole (principle 11): hidden until the first requests of the content have
  answered, then in at once: a fade, and its cards one after the other (staggerCards); after 300 ms
  (`HOLD` in lib/reveal.svelte.ts) it shows anyway, and what still loads shows its skeleton. A new
  `key` hides the content again until the next one is ready (a tab of a page). Inside a Reveal that
  still holds, the outer one waits for this one and shows both. The shell wraps every page in one;
  a page wraps the part that changes with its tabs.

    <Reveal key={tab}>{#if tab === "files"}<FilesTab … />{:else}…{/if}</Reveal>
-->
<script lang="ts">
  import type { Snippet } from "svelte";
  import RevealGate from "./RevealGate.svelte";

  let {
    key = "",
    ready = true,
    children,
  }: {
    /** A new value shows the content again with its entrance, once it is ready. */
    key?: unknown;
    /** False holds the content whatever else loads (the page's code is on its way). */
    ready?: boolean;
    children: Snippet;
  } = $props();
</script>

{#key key}
  <RevealGate {ready}>{@render children()}</RevealGate>
{/key}
