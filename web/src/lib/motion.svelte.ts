// The motion of the UI (see **Motion** in src/README.md): short, ease-out, and none under reduced
// motion. CSS animations live in app.css; these are the parts that need script.

import { slide } from "svelte/transition";
import { cubicOut } from "svelte/easing";

/** True when the person asked for less motion. */
export const reducedMotion = () => typeof matchMedia === "function" && matchMedia("(prefers-reduced-motion: reduce)").matches;

/** What opens under a row or a toggle: it slides down to its height and back up. `transition:expand`. */
export function expand(node: Element) {
  return slide(node, { duration: reducedMotion() ? 0 : 180, easing: cubicOut });
}

/** The cards of a page or a tab that stagger in (later ones come with the last), and the step between them. */
const STAGGER_CARDS = 8;
const STAGGER_STEP = 60;

/**
 * The cards of what a Reveal shows fade in one after the other, in the order of the page (the
 * outermost cards: a card inside a card comes with it). Call it in the same flush that shows the
 * content, so no card paints before its turn.
 */
export function staggerCards(root: HTMLElement) {
  if (reducedMotion()) return;
  const sel = '[data-slot="card"], [data-slot="item-card"]';
  const cards = [...root.querySelectorAll<HTMLElement>(sel)].filter((c) => !c.parentElement?.closest(sel) || !root.contains(c.parentElement.closest(sel)));
  cards.forEach((c, i) => {
    c.style.animationDelay = `${Math.min(i, STAGGER_CARDS) * STAGGER_STEP}ms`;
    c.classList.add("animate-card-in");
    const done = (e: AnimationEvent) => {
      if (e.target !== c) return;
      c.removeEventListener("animationend", done);
      c.classList.remove("animate-card-in");
      c.style.animationDelay = "";
    };
    c.addEventListener("animationend", done);
  });
}
