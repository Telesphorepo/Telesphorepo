<!--
  The choice of view for a list of files or versions: List · Tree · Columns · Cover Flow, as one
  Segmented switch with icons. Offer only the views that carry meaning for the place (Cover Flow
  only where time is the axis: the versions and builds of one artifact). Every view renders in the
  same area, so a switch keeps the layout around it. Hold the value in a ViewChoice
  (lib/view.svelte.ts), which remembers it per user. Arrow keys move between the views; under
  640px the labels hide and the icons keep their names for screen readers.

    const view = new ViewChoice("versions", ["list", "coverflow"]);
    <ViewSwitcher bind:value={view.value} views={view.views} />
-->
<script lang="ts">
  import { viewLook, type ViewKind } from "$lib/view.svelte";
  import Segmented from "./Segmented.svelte";

  let {
    value = $bindable(),
    views,
    label = "View",
  }: {
    value: ViewKind;
    views: ViewKind[];
    /** Accessible name of the control. */
    label?: string;
  } = $props();

  const options = $derived(views.map((v) => ({ value: v, label: viewLook[v].label, icon: viewLook[v].icon })));
</script>

<Segmented bind:value {options} {label} fit iconsOnPhone />
