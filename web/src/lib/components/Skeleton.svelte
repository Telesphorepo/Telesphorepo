<!--
  One bar of a skeleton: the shape of a line of text that is on its way, with a light that sweeps
  across it (app.css; still under reduced motion). Only Loading, DataTable, ItemList and SourceGrid
  draw skeletons, in the shape of what they will show; a page never draws its own.
-->
<script lang="ts">
  import { cn } from "$lib/utils";

  let { width, class: className }: { width?: string; class?: string } = $props();
</script>

<span data-slot="skeleton" aria-hidden="true" class={cn("block h-3 rounded-full", className)} style:width></span>
