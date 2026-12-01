<!-- One showing of a Reveal (see Reveal.svelte): the gate its content reports its loads to. -->
<script lang="ts">
  import type { Snippet } from "svelte";
  import { Gate, currentGate, provideGate } from "$lib/reveal.svelte";
  import { staggerCards } from "$lib/motion.svelte";

  let { ready, children }: { ready: boolean; children: Snippet } = $props();

  const gate = new Gate(currentGate());
  provideGate(gate);
  let root = $state<HTMLElement | null>(null);

  $effect(() => {
    gate.ready = ready;
  });
  $effect(() => () => gate.dispose());
  // The cards fade in one after the other, set before the first paint of the shown content.
  $effect.pre(() => {
    if (gate.open && gate.animate && root) staggerCards(root);
  });
</script>

<div
  bind:this={root}
  data-slot="reveal"
  aria-busy={gate.open ? undefined : "true"}
  class={gate.open ? (gate.animate ? "animate-reveal" : undefined) : "pointer-events-none opacity-0"}
>
  {@render children()}
</div>
