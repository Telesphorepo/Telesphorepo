// The fill of the open item of a sidebar, a tab row or a switch (Segmented, Tabs) slides to the
// next open item. One element under the items carries the fill; the open item (`aria-current`,
// a selected tab, a checked radio) drops its own while the slider stands in for it (app.css). The first
// place, and a row whose open item went away, take no slide. Under reduced motion it jumps.

/** `use:slidingFill` on the element around the items (a nav). */
const OPEN = '[aria-current="page"], [role="tab"][aria-selected="true"], [role="radio"][aria-checked="true"]';

export function slidingFill(nav: HTMLElement) {
  const fill = document.createElement("span");
  fill.setAttribute("data-slot", "sliding-fill");
  fill.setAttribute("aria-hidden", "true");
  nav.prepend(fill);
  let placed = false;

  const place = () => {
    const el = nav.querySelector<HTMLElement>(OPEN);
    if (!el || !el.offsetParent) {
      fill.style.opacity = "0";
      nav.removeAttribute("data-fill");
      placed = false;
      return;
    }
    // Offsets from the nav, whatever the item sits in (the list items of the sidebar).
    let x = 0;
    let y = 0;
    for (let n: HTMLElement | null = el; n && n !== nav; n = n.offsetParent as HTMLElement | null) {
      x += n.offsetLeft;
      y += n.offsetTop;
    }
    fill.style.transition = placed ? "" : "none";
    fill.style.transform = `translate(${x}px, ${y}px)`;
    fill.style.width = `${el.offsetWidth}px`;
    fill.style.height = `${el.offsetHeight}px`;
    fill.style.opacity = "1";
    nav.setAttribute("data-fill", "");
    if (!placed) {
      void fill.offsetWidth;
      fill.style.transition = "";
    }
    placed = true;
  };

  place();
  const mo = new MutationObserver(place);
  mo.observe(nav, { subtree: true, childList: true, attributes: true, attributeFilter: ["aria-current", "aria-selected", "aria-checked"] });
  const ro = new ResizeObserver(place);
  ro.observe(nav);
  return {
    destroy() {
      mo.disconnect();
      ro.disconnect();
      fill.remove();
    },
  };
}
