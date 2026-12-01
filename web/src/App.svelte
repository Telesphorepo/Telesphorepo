<!--
  The shell: loads the user, the formats and the server's identity (name and logo), matches the hash route against the pages of the UI
  modules, checks access (auth.allows), and renders the page inside the app shell. Pages never check the route access themselves (a repository page
  checks the caller's permissions on that repository). The page shows whole (Reveal): hidden until
  its code and its first data are there, at most 300 ms. Pointing at a link (or focusing it) loads
  the code of the page it opens, so the click waits only for the data.
-->
<script lang="ts">
  import { ModeWatcher } from "mode-watcher";
  import { Toaster } from "$lib/components/ui/sonner";
  import * as Tooltip from "$lib/components/ui/tooltip";
  import { auth } from "$lib/auth.svelte";
  import type { Component } from "svelte";
  import { match, navigate, router, type PageProps } from "$lib/router.svelte";
  import type { PageDef } from "./modules/types";
  import { formats } from "$lib/formats/registry.svelte";
  import { brand } from "$lib/brand.svelte";
  import { current } from "$lib/current.svelte";
  import { pages, setupPaths } from "./modules";
  import Reveal from "$lib/components/Reveal.svelte";
  import AppShell from "$lib/layouts/AppShell.svelte";
  import UnsavedGuard from "$lib/layouts/UnsavedGuard.svelte";
  import Loading from "$lib/components/Loading.svelte";
  import ErrorState from "$lib/components/ErrorState.svelte";
  import EmptyState from "$lib/components/EmptyState.svelte";
  import { Button } from "$lib/components/ui/button";
  import ShieldIcon from "@lucide/svelte/icons/shield";
  import CompassIcon from "@lucide/svelte/icons/compass";

  auth.load();
  formats.load();
  brand.load();

  const matched = $derived(current.match);

  // Redirects, sign-in for user pages, and the setup-only session.
  $effect(() => {
    if (!auth.ready) return;
    const to = current.redirect;
    if (to && to !== router.path) {
      navigate(to, { query: Object.fromEntries(router.query), replace: true });
      return;
    }
    const r = matched?.route;
    if (r && r.access !== "any" && !auth.user) {
      navigate("/login", { query: { next: router.path + (router.search ? "?" + router.search : "") }, replace: true });
      return;
    }
    // A setup-only session reaches only the setup routes, so every other page (one open to anyone
    // too: its requests carry the session) sends it to the setup page.
    if (auth.setupOnly && r && router.path !== "/login" && !setupPaths.includes(router.path)) {
      navigate(setupPaths[0], { replace: true });
    }
  });

  $effect(() => {
    document.title = matched ? `${matched.route.title} · ${brand.name}` : brand.name;
  });

  // A signed-in person without the permission of the route.
  const forbidden = $derived(!!matched && !!auth.user && !auth.allows(matched.route.access, matched.params));
  // Load the page module only when the route changes, not on every path change within it (a page
  // keeps its state while its params change, e.g. folders of one repo). A page renders only while
  // its own route matches, so the page that is leaving never gets the params of the next route.
  const route = $derived(matched?.route);
  let loaded = $state.raw<{ route: PageDef; Page: Component<PageProps> } | null>(null);
  let loadError = $state("");
  $effect(() => {
    const r = route;
    if (!r) return;
    let live = true;
    loadError = "";
    r.page().then(
      (mod) => live && (loaded = { route: r, Page: mod.default }),
      (e) => live && (loadError = e instanceof Error ? e.message : String(e)),
    );
    return () => (live = false);
  });

  // Load the code of the page a link opens while the pointer is on it, before the click.
  const preloaded = new Set<PageDef>();
  function preload(e: Event) {
    const a = (e.target as Element | null)?.closest?.('a[href^="#/"]');
    if (!a) return;
    const r = match(pages, (a.getAttribute("href") ?? "").slice(1).split("?")[0])?.route;
    if (!r || preloaded.has(r)) return;
    preloaded.add(r);
    r.page().catch(() => preloaded.delete(r));
  }

  // The page shows once its code is there (and its first data: see Reveal).
  const pageReady = $derived(!!loadError || (!!loaded && !!matched && loaded.route === matched.route));
  const revealKey = $derived(current.redirect ? "redirect" : (matched?.route ?? "none"));
</script>

<svelte:window onpointerover={preload} onfocusin={preload} />

<ModeWatcher />
<Toaster position="bottom-right" />
<UnsavedGuard />

<Tooltip.Provider delayDuration={400}>
  {#if auth.ready && brand.ready}
    <AppShell sidebar={matched && matched.route.layout !== "app" ? matched.route.layout : undefined}>
      <Reveal key={revealKey} ready={!matched || forbidden || !!current.redirect || pageReady}>
      {#if current.redirect}
        <Loading rows={4} />
      {:else if !matched}
        <EmptyState icon={CompassIcon} title="This page does not exist" description="Check the address, or start from the repositories.">
          <Button href="#/browse">Open repositories</Button>
        </EmptyState>
      {:else if forbidden}
        <EmptyState icon={ShieldIcon} title="You cannot open this page" description="It needs a permission that you do not hold. Ask an administrator if you need it." />
      {:else if matched.route.access === "any" || auth.user}
        {#if loadError}
          <ErrorState error={loadError} title="The page did not load" onRetry={() => location.reload()} />
        {:else if loaded && loaded.route === matched.route}
          <loaded.Page params={matched.params} query={router.query} />
        {:else}
          <Loading rows={4} />
        {/if}
      {/if}
      </Reveal>
    </AppShell>
  {/if}
</Tooltip.Provider>
