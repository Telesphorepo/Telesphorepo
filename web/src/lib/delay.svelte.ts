import { onMount } from "svelte";

/** `on` turns true `ms` after the component that makes it mounts: a loading state that a fast answer never shows. */
export class Delayed {
  on = $state(false);

  constructor(ms: number) {
    onMount(() => {
      const t = setTimeout(() => (this.on = true), ms);
      return () => clearTimeout(t);
    });
  }
}

/** How long a skeleton waits before it shows, in ms: shorter than a Reveal's hold, so a page that shows before its data has its skeletons. */
export const SKELETON_DELAY = 200;

/** Widths of the bars of a skeleton, row after row, so the rows do not read as one block. */
export const skeletonWidths = ["62%", "44%", "74%", "52%", "68%", "38%", "56%", "48%"];
