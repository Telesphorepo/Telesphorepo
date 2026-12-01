// A page appears whole (principle 11). A Reveal (lib/components/Reveal.svelte) keeps what it holds
// hidden until the first requests of its content have answered, then shows it all at once with a
// short entrance; past `HOLD` ms it shows it anyway, and what still loads shows its skeleton.
//
// Every Resource and Keyset created while a component starts (lib/load.svelte.ts) finds the
// nearest Reveal through the context and reports its loads to it while it holds. A load that an
// answer starts (a part that renders only once the repository has loaded) counts too: the Reveal
// opens only when nothing is pending after Svelte has rendered the last answer.

import { getContext, setContext, tick } from "svelte";

/** How long a Reveal waits for its content at most, in ms. */
export const HOLD = 300;

const KEY = Symbol("reveal");

export class Gate {
  /** True once the content shows. */
  open = $state(false);
  /** True when the content shows with its own entrance: not inside a Reveal that still holds (that one shows both). */
  animate = $state(true);
  #parent: Gate | undefined;
  #pending = 0;
  #ready = false;
  #timer: ReturnType<typeof setTimeout>;
  #opened: Promise<void>;
  #resolve!: () => void;

  constructor(parent?: Gate) {
    this.#opened = new Promise((r) => (this.#resolve = r));
    // Inside a Reveal that still holds, the outer one shows both: it waits for this one too.
    this.#parent = parent;
    if (parent && !parent.open) parent.track(this.#opened);
    this.#timer = setTimeout(() => this.#show(), HOLD);
  }

  /** Counts a load while the content is hidden. */
  track(p: Promise<unknown>) {
    if (this.open) return;
    this.#pending++;
    const done = () => {
      this.#pending--;
      this.#check();
    };
    p.then(done, done);
  }

  /** `ready` false holds the content whatever else loads (the page's code is on its way). */
  set ready(v: boolean) {
    this.#ready = v;
    this.#check();
  }

  async #check() {
    if (this.open || this.#pending || !this.#ready) return;
    // Let Svelte render the answers: what they mount may ask for more.
    await tick();
    await new Promise((r) => setTimeout(r));
    if (!this.#pending && this.#ready) this.#show();
  }

  #show() {
    if (this.open) return;
    this.animate = !this.#parent || this.#parent.open;
    this.open = true;
    clearTimeout(this.#timer);
    this.#resolve();
  }

  dispose() {
    clearTimeout(this.#timer);
    this.#resolve();
  }
}

/** The Reveal around the component that starts now, if any; undefined outside a component's start. */
export function currentGate(): Gate | undefined {
  try {
    return getContext<Gate | undefined>(KEY);
  } catch {
    return undefined;
  }
}

export function provideGate(g: Gate) {
  setContext(KEY, g);
}
