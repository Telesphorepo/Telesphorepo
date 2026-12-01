<!--
  One person (People). The identity card shows the avatar, how the person signs in, the email and
  a disabled account, with the account actions; the role shows once, in Server permissions. Server permissions holds the role (ServerPermissionPicker: Member,
  Administrator, or Custom with one switch per permission); the save bar saves it after a
  confirm. For an account whose permissions single sign-on manages, the section shows the role and
  the permissions read-only, with a link to Sign-in options for a person who can open it. The
  Repositories card lists the repositories where the person holds a grant, with the phrase of
  their permissions there under its name, and one line under the list counts the public
  repositories they can also download from. Past ten of them a search field keeps the ones whose
  name holds what is typed (GET /api/users/{name}/access?q=, 250 ms after the last key). Give
  access opens the grant dialog: the repositories the caller manages access of on the left, each
  that the person has a grant on with what they hold there (GET /api/users/{name}/access?name=),
  the ones it gives or changes on the right, each with its own permissions; Change edits one
  repository and Remove takes its access; picked rows get one set of permissions, or lose their
  access. Every change of permissions, of the server or of a repository, waits for the one
  SaveBar: the list shows the access as it will be (a repository given marked New, one removed
  gone), and Save asks first, listing what changes, when the server permissions change or a
  repository's access goes. The account actions (Reset password, Disable, Enable) act at once,
  each behind its own question.
-->
<script lang="ts">
  import { untrack } from "svelte";
  import { toast } from "svelte-sonner";
  import { api, ApiError, type Repo, type PermId, type User, type UserRepoAccess } from "$lib/api";
  import { Keyset, Resource, Searched, type TableSource } from "$lib/load.svelte";
  import { href, repoPath, repoSettingsPath } from "$lib/router.svelte";
  import { auth } from "$lib/auth.svelte";
  import { allReposPermissions, labelOf, repoPhrase, serverRole, sortServerPermissions } from "$lib/permissions";
  import { count, someNames } from "$lib/words";
  import { Button } from "$lib/components/ui/button";
  import { Input } from "$lib/components/ui/input";
  import * as InputGroup from "$lib/components/ui/input-group";
  import PageHeader from "$lib/components/PageHeader.svelte";
  import Section from "$lib/components/Section.svelte";
  import Toolbar from "$lib/components/Toolbar.svelte";
  import FormSection from "$lib/components/FormSection.svelte";
  import ItemList from "$lib/components/ItemList.svelte";
  import CompactEmpty from "$lib/components/CompactEmpty.svelte";
  import EmptyState from "$lib/components/EmptyState.svelte";
  import ErrorState from "$lib/components/ErrorState.svelte";
  import Loading from "$lib/components/Loading.svelte";
  import FormatIcon from "$lib/components/FormatIcon.svelte";
  import StatusBadge from "$lib/components/StatusBadge.svelte";
  import UserAvatar from "$lib/components/UserAvatar.svelte";
  import FormField from "$lib/components/FormField.svelte";
  import ConfirmDialog from "$lib/components/ConfirmDialog.svelte";
  import ShortFormDialog from "$lib/components/ShortFormDialog.svelte";
  import SaveBar from "$lib/components/SaveBar.svelte";
  import ServerPermissionPicker from "$lib/components/ServerPermissionPicker.svelte";
  import GrantDialog, { sameSet, type GrantChoice, type GrantItem } from "../../settings/repos/GrantDialog.svelte";
  import PlusIcon from "@lucide/svelte/icons/plus";
  import LockIcon from "@lucide/svelte/icons/lock";
  import DatabaseIcon from "@lucide/svelte/icons/database";
  import ShieldCheckIcon from "@lucide/svelte/icons/shield-check";
  import UserXIcon from "@lucide/svelte/icons/user-x";
  import SearchXIcon from "@lucide/svelte/icons/search-x";
  import SearchIcon from "@lucide/svelte/icons/search";

  let { name }: { name: string } = $props();

  const id = $props.id();
  const person = untrack(() => name);

  // null: no account of that name.
  const user = new Resource<User | null>(async () => {
    try {
      return await api.users.get(person);
    } catch (e) {
      if (e instanceof ApiError && e.status === 404) return null;
      throw e;
    }
  });
  const u = $derived(user.data);
  const self = $derived(person === auth.user?.username);
  // The only enabled administrator keeps the role and stays enabled; the server refuses it too.
  const admins = new Resource(() => api.users.administrators());
  const onlyAdmin = $derived(admins.data?.length === 1 && admins.data[0] === person);
  const sso = $derived(u?.kind === "oidc");
  const allRepos = $derived(allReposPermissions().some((p) => !!u?.permissions?.includes(p)));
  // The server permissions of the caller: they give and remove only these.
  const mine = $derived((auth.user?.permissions ?? []) as PermId[]);
  // People changes the password of a person only when it holds every permission of that person.
  const covers = $derived(!!u && (u.permissions ?? []).every((p) => mine.includes(p)));

  // --- server permissions ---
  let serverSaved = $state<PermId[]>([]);
  let serverValue = $state<PermId[]>([]);
  $effect(() => {
    const p = u?.permissions;
    if (p) untrack(() => ((serverSaved = sortServerPermissions(p)), (serverValue = sortServerPermissions(p))));
  });
  const added = $derived(serverValue.filter((p) => !serverSaved.includes(p)));
  const removed = $derived(serverSaved.filter((p) => !serverValue.includes(p)));
  // Becoming an administrator or a member is one line; other changes name each permission.
  const serverChanges = $derived.by(() => {
    const to = serverRole(serverValue);
    if (to === "administrator") return [`${person} gets every server permission and becomes an administrator`];
    if (to === "member") return [`${person} loses every server permission and becomes a member`];
    return [...added.map((p) => `${person} gets ${labelOf(p)}`), ...removed.map((p) => `${person} loses ${labelOf(p)}`)];
  });

  // --- repositories ---
  // Every repository of the person; the search asks for the names that hold the typed text and
  // shows this list again when the field is empty.
  const access = new Keyset<UserRepoAccess>((p) => api.users.access(person, p));
  const found = new Searched<UserRepoAccess>((q) => (q ? new Keyset((p) => api.users.access(person, p, q.toLowerCase())) : access));
  const reloadAccess = () => Promise.all([access.reload(), found.query ? found.reload() : undefined]);
  // The public repositories that are not groups, for the line under the grants.
  const overview = new Resource(() => api.overview());

  // Only the grants are rows; the public repositories without one are counted in one line under them.
  type Row = { repo: string; format: string; public: boolean; perms: PermId[]; fresh?: boolean };
  const grantsOf = (items: readonly UserRepoAccess[]) =>
    items.filter((r) => r.via === "permission").map((r): Row => ({ repo: r.repo, format: r.format, public: r.public, perms: r.perms ?? [] }));

  // --- the edits of repository access: what the SaveBar saves ---
  /** Each repository whose permissions change: the set the person will hold ([] removes the access), what they hold now, and its row. */
  type RepoEdit = { perms: PermId[]; had: PermId[]; format: string; public: boolean };
  let repoEdit = $state<Record<string, RepoEdit>>({});
  const repoChanged = $derived(Object.keys(repoEdit).filter((r) => !sameSet(repoEdit[r].perms, repoEdit[r].had)));
  const repoGone = $derived(repoChanged.filter((r) => !repoEdit[r].perms.length));
  function stage(repo: string, perms: PermId[], had: PermId[], format: string, isPublic: boolean) {
    const next = { ...repoEdit };
    const base = repoEdit[repo]?.had ?? had;
    if (sameSet(perms, base)) delete next[repo];
    else next[repo] = { perms, had: base, format, public: isPublic };
    repoEdit = next;
  }
  // The rows as they will be: the edits over the rows on screen, and the repositories given.
  const q = $derived(found.query.toLowerCase());
  const rows = $derived.by((): Row[] => {
    const base = grantsOf(found.items).map((r) => ({ ...r, perms: repoEdit[r.repo]?.perms ?? r.perms }));
    const shownNames = new Set(base.map((r) => r.repo));
    const given = Object.entries(repoEdit)
      .filter(([r, e]) => !e.had.length && e.perms.length && !shownNames.has(r) && (!q || r.toLowerCase().includes(q)))
      .map(([r, e]): Row => ({ repo: r, format: e.format, public: e.public, perms: e.perms, fresh: true }));
    return [...given, ...base].filter((r) => r.perms.length);
  });
  const rowOf = (repo: string) => rows.find((r) => r.repo === repo);
  // Of the whole list, whatever the search: the public line and the search field.
  const allRows = $derived(grantsOf(access.items));
  const publicOnly = $derived(
    Math.max(0, (overview.data?.public_repos ?? 0) - access.items.filter((x) => x.via === "permission" && x.public && x.kind !== "group").length),
  );
  // The search shows once the list passes ten repositories, and stays while a search runs.
  const searchable = $derived(allRows.length > 10 || access.hasMore || !!found.text.trim() || !!found.query);
  const source: TableSource<Row> = {
    get items() {
      return rows;
    },
    get loading() {
      return found.loading;
    },
    get error() {
      return found.error;
    },
    reload: () => found.reload(),
    get hasMore() {
      return found.hasMore;
    },
    get loadingMore() {
      return found.loadingMore;
    },
    more: () => found.more(),
  };

  const repoCount = (n: number) => count(n, "repository", "repositories");
  const held = (names: string[]) => auth.heldOnAll(names);
  // The repository settings when the caller can open them, else the repository's files.
  const repoHref = (repo: string) => href(auth.managesRepo(repo) ? repoSettingsPath(repo, "access") : repoPath(repo));

  let picked = $state(new Set<string>());
  const pickedNames = $derived([...picked].sort((a, b) => a.localeCompare(b)));
  // A new search starts with nothing picked.
  $effect(() => {
    void found.query;
    untrack(() => (picked = new Set()));
  });

  async function afterChange() {
    picked = new Set();
    if (self) await auth.load();
    await Promise.all([reloadAccess(), admins.reload()]);
  }

  /** Takes the access of the person to these repositories out of the draft. */
  function removeAccess(names: string[]) {
    for (const n of names) {
      const r = rowOf(n);
      stage(n, [], r?.fresh ? [] : (repoEdit[n]?.had ?? r?.perms ?? []), r?.format ?? "", r?.public ?? false);
    }
    picked = new Set();
  }

  // --- give access and change permissions ---
  let giveOpen = $state(false);
  // The repositories where the caller holds Manage access whose name holds q (GET /api/repos?perm=repo.access),
  // each with what the person holds there by a grant (GET /api/users/{name}/access?name=): picking one changes it.
  const formatOf = new Map<string, string>();
  const publicOf = new Map<string, boolean>();
  async function findRepos(q: string, after?: string) {
    const page = await api.repos.list({ q, perm: ["repo.access"] }, { after, limit: 50 });
    for (const r of page.items) {
      formatOf.set(r.name, r.format);
      publicOf.set(r.name, r.anonymous_read);
    }
    const theirs = new Map(
      (await api.users.accessTo(person, page.items.map((r) => r.name))).filter((x) => x.via === "permission").map((x) => [x.repo, x.perms]),
    );
    return {
      next: page.next,
      items: page.items.map(
        (r): GrantChoice => ({
          id: r.name,
          label: r.name,
          detail: r.anonymous_read ? "Public: anyone can download" : undefined,
          has: repoEdit[r.name] ? repoEdit[r.name].perms : theirs.get(r.name),
        }),
      ),
    };
  }
  function give(items: GrantItem[]) {
    for (const i of items) {
      const r = rowOf(i.id);
      stage(i.id, i.perms, repoEdit[i.id]?.had ?? (r && !r.fresh ? r.perms : (i.had ?? [])), formatOf.get(i.id) ?? r?.format ?? "", publicOf.get(i.id) ?? r?.public ?? false);
    }
  }

  let changeTargets = $state<string[]>([]);
  let changeStart = $state<PermId[]>([]);
  let changeOpen = $state(false);
  function openChange(names: string[], start: PermId[]) {
    changeTargets = names;
    changeStart = start;
    changeOpen = true;
  }
  function change(items: GrantItem[]) {
    for (const i of items) {
      const r = rowOf(i.id);
      stage(i.id, i.perms, repoEdit[i.id]?.had ?? (r && !r.fresh ? r.perms : []), r?.format ?? "", r?.public ?? false);
    }
    picked = new Set();
  }

  // --- Save: the server permissions and the repository access, from one SaveBar ---
  let saveConfirm = $state(false);
  const serverChanged = $derived(added.length + removed.length > 0);
  const repoLines = $derived([
    ...(repoGone.length
      ? [
          `${person} loses every permission on ${someNames(repoGone)}, but can still download from a public one; their read tokens lose this access too`,
        ]
      : []),
  ]);
  const editCount = $derived(added.length + removed.length + repoChanged.length);
  function discard() {
    serverValue = [...serverSaved];
    repoEdit = {};
  }
  function save() {
    if (serverChanged || repoGone.length) saveConfirm = true;
    else return apply();
  }
  async function apply() {
    try {
      if (serverChanged) user.data = await api.users.setPermissions(person, serverValue);
      const sets = new Map<string, { users: string[]; repos: string[]; perms: PermId[] }>();
      for (const r of repoChanged.filter((r) => repoEdit[r].perms.length)) {
        const perms = [...repoEdit[r].perms].sort();
        const k = perms.join(",");
        const g = sets.get(k);
        if (g) g.repos.push(r);
        else sets.set(k, { users: [person], repos: [r], perms });
      }
      if (sets.size) await api.grants.setGroups([...sets.values()]);
      if (repoGone.length) await api.grants.set([person], repoGone, []);
      repoEdit = {};
      toast.success(`Saved the permissions of ${person}.`);
    } finally {
      await afterChange();
    }
  }

  // --- the account ---
  type Kind = "disable" | "enable";
  let action = $state<Kind | null>(null);
  let confirmAccount = $state(false);
  const ask = (k: Kind) => ((action = k), (confirmAccount = true));
  const accountText = $derived.by(() => {
    const n = person;
    switch (action) {
      case "disable":
        return {
          title: `Disable ${n}?`,
          label: "Disable account",
          destructive: true,
          changes: [`${n} is signed out and cannot sign in`, `The read tokens, devices and publish tokens of ${n} stop working`],
          run: () => api.users.setDisabled([n], true),
          done: `${n} is now disabled.`,
        };
      case "enable":
        return {
          title: `Enable ${n}?`,
          label: "Enable account",
          destructive: false,
          changes: [`${n} can sign in again`],
          run: () => api.users.setDisabled([n], false),
          done: `${n} can sign in again.`,
        };
      default:
        return { title: "", label: "", destructive: false, changes: [] as string[], run: async () => {}, done: "" };
    }
  });

  async function applyAccount() {
    const t = accountText;
    await t.run();
    toast.success(t.done);
    // The state decides which repositories the person can use.
    await Promise.all([user.reload(), admins.reload(), afterChange()]);
  }

  let pwOpen = $state(false);
  let password = $state("");
  async function resetPassword() {
    user.data = await api.users.update(person, { password });
    toast.success(`Reset the password of ${person}`);
  }

  const notYou = "Another person with People can do this.";
  const onlyAdminText = "The only administrator stays enabled. Make another person an administrator first.";
  const notCovered = "You can do this only for a person whose permissions you all hold.";
</script>

{#if u === undefined && user.error}
  <PageHeader title={person} description="Their server permissions, repository access and sign-in." />
  <ErrorState error={user.error} title="The account of {person} did not load" onRetry={user.reload} />
{:else if u === undefined}
  <PageHeader title={person} description="Their server permissions, repository access and sign-in." />
  <Loading rows={6} />
{:else if u === null}
  <PageHeader title={person} description="Their server permissions, repository access and sign-in." />
  <EmptyState icon={SearchXIcon} title="Person not found" description="No account named {person} exists. It may have been renamed or never created.">
    <Button variant="outline" href={href("/settings/people")}>Show all people</Button>
  </EmptyState>
{:else}
  <PageHeader title={u.username} description="Their server permissions, repository access and sign-in.">
    {#snippet meta()}{#if self}<span class="text-muted-foreground">you</span>{/if}{/snippet}
  </PageHeader>

  <Section>
    <div class="flex flex-wrap items-center gap-x-6 gap-y-4">
      <div class="flex min-w-0 grow basis-64 items-center gap-4">
        <UserAvatar name={u.username} size="lg" />
        <div class="min-w-0">
          <!-- The role shows once, in Server permissions below. -->
          <p class="flex flex-wrap items-center gap-2 text-label">
            {sso ? "Signs in with single sign-on" : "Signs in with a password"}
            {#if u.disabled}<StatusBadge tone="warning">Disabled</StatusBadge>{/if}
          </p>
          {#if u.email}<p class="mt-1 truncate text-meta text-muted-foreground" title={u.email}>{u.email}</p>{/if}
        </div>
      </div>
      <div data-slot="header-actions" class="flex flex-wrap items-center gap-2">
        {#if !sso}
          <Button
            variant="outline"
            size="sm"
            disabled={!covers || self}
            title={self ? "Change your own password under Your account, Security: it asks for the current one." : covers ? undefined : notCovered}
            onclick={() => ((password = ""), (pwOpen = true))}>Reset password</Button
          >
        {/if}
        {#if u.disabled}
          <Button variant="outline" size="sm" onclick={() => ask("enable")}>Enable account</Button>
        {:else}
          <Button
            variant="ghost"
            size="sm"
            class="hover:bg-destructive/10 hover:text-destructive"
            disabled={self || onlyAdmin}
            title={self ? notYou : onlyAdmin ? onlyAdminText : undefined}
            onclick={() => ask("disable")}>Disable account</Button
          >
        {/if}
      </div>
    </div>
  </Section>

  <FormSection
    title="Server permissions"
    description={u.permissions_managed
      ? "Single sign-on manages these permissions: the groups of the person at the identity provider set them at each sign-in."
      : "What this person manages on the server, beyond the repositories below."}
  >
    {#snippet actions()}
      {#if u.permissions_managed && auth.can("signin.manage")}<Button variant="outline" size="sm" href={href("/settings/sign-in")}>Open sign-in options</Button>{/if}
    {/snippet}
    <ServerPermissionPicker id="{id}-server" readonly={u.permissions_managed} held={mine} keepAdmin={onlyAdmin} bind:value={serverValue} />
  </FormSection>

  <Section title="Repositories">
    {#snippet actions()}
      {#if !allRepos && !u.disabled}<Button variant="outline" size="sm" onclick={() => (giveOpen = true)}><PlusIcon />Give access</Button>{/if}
    {/snippet}
    {#if allRepos}
      <CompactEmpty icon={ShieldCheckIcon} text="With All repositories, {person} holds every permission on every repository." />
    {:else if u.disabled}
      <CompactEmpty icon={UserXIcon} text="A disabled account cannot use any repository. Enable the account to restore its access." />
    {:else}
      {#if searchable}
        <Toolbar>
          <InputGroup.Root class="sm:w-72">
            <InputGroup.Addon><SearchIcon /></InputGroup.Addon>
            <InputGroup.Input bind:value={found.text} type="search" placeholder="Search by name" aria-label="Search the repositories of {person} by name" />
          </InputGroup.Root>
        </Toolbar>
      {/if}
      <ItemList
        {source}
        caption="Repositories {person} can use"
        key={(r) => r.repo}
        href={(r) => repoHref(r.repo)}
        bind:picked
        pickable={(r) => auth.canRepo(r.repo, "repo.access")}
        pickLabel={(r) => r.repo}
      >
        {#snippet leading(r)}<FormatIcon format={r.format} class="size-5" />{/snippet}
        {#snippet title(r)}{r.repo}{/snippet}
        {#snippet badges(r)}{#if r.fresh}<StatusBadge tone="success">New</StatusBadge>{/if}{#if !r.public}<LockIcon class="size-3.5 text-muted-foreground" aria-label="Private" />{/if}{/snippet}
        {#snippet meta(r)}{repoPhrase(r.perms)}{/snippet}
        {#snippet trailing(r)}
          {#if auth.canRepo(r.repo, "repo.access")}
            <Button variant="ghost" size="sm" aria-label="Change the permissions of {person} on {r.repo}" onclick={() => openChange([r.repo], r.perms)}>Change</Button>
            <Button
              variant="ghost"
              size="sm"
              class="hover:bg-destructive/10 hover:text-destructive"
              aria-label="Remove the access of {person} to {r.repo}"
              onclick={() => removeAccess([r.repo])}>Remove</Button
            >
          {/if}
        {/snippet}
        {#snippet bulk()}
          <Button variant="outline" size="sm" onclick={() => openChange(pickedNames, ["repo.download"])}>Change permissions</Button>
          <Button variant="ghost" size="sm" class="hover:bg-destructive/10 hover:text-destructive" onclick={() => removeAccess(pickedNames)}>Remove access</Button>
        {/snippet}
        {#snippet empty()}
          {#if found.query}
            <CompactEmpty icon={SearchXIcon} text="No repository's name holds “{found.query}”." />
          {:else}
            <CompactEmpty icon={DatabaseIcon} text="None yet. Give {person} access to a repository." />
          {/if}
        {/snippet}
      </ItemList>
      {#if publicOnly && !found.query}
        <p class="mt-4 text-meta text-muted-foreground">
          Can also download from the
          <a class="text-link underline-offset-4 hover:underline" href={href("/browse")}>{publicOnly === 1 ? "1 public repository" : `${publicOnly} public repositories`}</a>.
        </p>
      {/if}
    {/if}
  </Section>

  <SaveBar count={editCount} onDiscard={discard} onSave={save} />
{/if}

<ConfirmDialog
  bind:open={saveConfirm}
  title="Save the permissions of {person}?"
  confirmLabel="Save permissions"
  destructive={removed.length > 0 || repoGone.length > 0}
  changes={[...(serverChanged ? serverChanges : []), ...repoLines]}
  onConfirm={apply}
/>

<ConfirmDialog
  bind:open={confirmAccount}
  title={accountText.title}
  confirmLabel={accountText.label}
  destructive={accountText.destructive}
  changes={accountText.changes}
  onConfirm={applyAccount}
/>

<GrantDialog
  bind:open={giveOpen}
  title="Give {person} access"
  noun={["repository", "repositories"]}
  search={findRepos}
  none="You manage the access of no repository."
  {held}
  submitLabel={(n) => (n ? `Give access to ${repoCount(n)}` : "Give access")}
  onGive={give}
>
  {#snippet leading(c)}{#if formatOf.get(c.id)}<FormatIcon format={formatOf.get(c.id) ?? ""} />{/if}{/snippet}
</GrantDialog>

<GrantDialog
  bind:open={changeOpen}
  title={changeTargets.length === 1 ? `Permissions of ${person} on ${changeTargets[0]}` : `Permissions of ${person} on ${repoCount(changeTargets.length)}`}
  description={changeTargets.length === 1 ? "Clear every permission to remove the access." : "Each repository gets this set. Clear every permission to remove the access."}
  noun={["repository", "repositories"]}
  targets={changeTargets}
  start={changeStart}
  {held}
  submitLabel={(_, perms) => (perms.length ? "Change permissions" : "Remove access")}
  onGive={change}
/>

<ShortFormDialog
  bind:open={pwOpen}
  title="Reset the password of {person}"
  description="The old password stops working at once."
  submitLabel="Reset password"
  canSubmit={!!password}
  onSubmit={resetPassword}
>
  <FormField label="New password" for="{id}-newpw">
    <Input id="{id}-newpw" type="password" autocomplete="new-password" bind:value={password} />
  </FormField>
</ShortFormDialog>
