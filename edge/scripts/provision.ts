// bun run provision [cloudflare.config.ts]
//
// Creates what the edge Worker needs in the Cloudflare account, from the cloudflare.config.ts that
// the server generates (in the Worker folder of Settings > Edge delivery, or GET
// /api/edge/cloudflare.config.ts for a checkout of the repository):
//
//   - each regional bucket (binding R2_<HINT>) with its location hint, when it does not exist
//   - the copy queue, when it does not exist
//   - the event notification rule of the home bucket: object-create and object-delete under
//     [s3.prefix/]blobs/, sent to the copy queue
//
// It runs again safely: it skips what exists. Run it after a region change, then `bun run deploy`.
//
// It runs cf as you are signed in: sign in once with `bunx cf auth login`. In CI, set
// CLOUDFLARE_API_TOKEN (Workers Admin, Workers R2 Storage Edit, Queues Edit, and Workers Routes
// Edit and Zone Read on the zones of the routes) instead. It asks nothing, so when your login
// reaches several accounts it needs CLOUDFLARE_ACCOUNT_ID (or `accountId` in cloudflare.config.ts).
//
// It refuses a config whose routes are not on the zone of their host, because a cross-zone
// fetch from the Worker would reach the origin without the client address. The zone of every
// route must be in the Cloudflare account of the Worker; cf deploy refuses one that is not.

export {};

const HINTS = ["wnam", "enam", "weur", "eeur", "apac", "oc"];
const NOTIFY_ACTIONS = [
  "PutObject",
  "CopyObject",
  "CompleteMultipartUpload",
  "DeleteObject",
  "LifecycleDeletion",
];

function fail(msg: string): never {
  console.error("provision: " + msg);
  process.exit(1);
  throw new Error(msg);
}

const decoder = new TextDecoder();

// cf runs a cf command of the pinned version. quiet captures its output: stdout is the standard
// output alone, out both streams.
function cf(args: string[], quiet: boolean): { ok: boolean; stdout: string; out: string } {
  const r = Bun.spawnSync([process.execPath, "x", "cf", ...args], {
    env: { ...process.env, CF_SEND_TELEMETRY: "false" },
    stdout: quiet ? "pipe" : "inherit",
    stderr: quiet ? "pipe" : "inherit",
    stdin: "ignore",
  });
  const stdout = r.stdout ? decoder.decode(r.stdout) : "";
  return { ok: r.exitCode === 0, stdout, out: stdout + (r.stderr ? decoder.decode(r.stderr) : "") };
}

function parseJSON<T>(raw: string): T | undefined {
  const trimmed = raw.trim();
  if (!trimmed) return undefined;
  try {
    return JSON.parse(trimmed) as T;
  } catch {
    return undefined;
  }
}

interface WhoAmI {
  authenticated?: unknown;
  tokenValid?: unknown;
  accounts?: { id?: unknown; name?: unknown }[];
}

// checkLogin fails unless cf is signed in (cf auth login, or CLOUDFLARE_API_TOKEN), and unless the
// account is clear: cf asks which account when a login reaches several, and it cannot ask here,
// since provision runs it without a terminal.
function checkLogin(accountID: string): void {
  const r = cf(["auth", "whoami", "--json"], true);
  const who = parseJSON<WhoAmI>(r.stdout);
  if (!who) fail(`cf auth whoami failed:\n${r.out}`);
  if (who.authenticated !== true || who.tokenValid === false) {
    fail("Sign in first: bunx cf auth login");
  }
  const accounts = (who.accounts ?? []).filter((a) => typeof a.id === "string") as { id: string; name?: unknown }[];
  const list = accounts.map((a) => `  ${typeof a.name === "string" ? a.name : "(no name)"}: ${a.id}`).join("\n");
  if (accountID !== "") {
    if (accounts.length > 0 && !accounts.some((a) => a.id === accountID)) {
      fail(`your Cloudflare login cannot reach the account ${accountID}. Your accounts are:\n${list}`);
    }
    return;
  }
  if (accounts.length > 1) {
    fail(
      `your Cloudflare login reaches ${accounts.length} accounts, and provision cannot ask which one. ` +
        `Set CLOUDFLARE_ACCOUNT_ID to the ID of the account of the R2 buckets (for example CLOUDFLARE_ACCOUNT_ID=${accounts[0].id} bun run provision), ` +
        `and use it for bun run deploy too. Your accounts are:\n${list}`,
    );
  }
}

function run(args: string[]): string {
  console.log("provision: cf " + args.join(" "));
  const r = cf(args, false);
  if (!r.ok) fail("cf " + args.slice(0, 3).join(" ") + " failed");
  return r.stdout;
}

interface QueueItem {
  queue_id?: unknown;
  queue_name?: unknown;
}

function findQueueID(name: string): string | undefined {
  for (let page = 1; page <= 100; page++) {
    const r = cf(["queues", "list", "--page", String(page), "--per-page", "100"], true);
    if (!r.ok) fail(`cannot list queues:\n${r.out}`);
    const parsed = parseJSON<QueueItem[] | { result?: QueueItem[] }>(r.stdout);
    const items = Array.isArray(parsed) ? parsed : Array.isArray(parsed?.result) ? parsed.result : [];
    for (const q of items) {
      if (q.queue_name === name && typeof q.queue_id === "string" && q.queue_id !== "") {
        return q.queue_id;
      }
    }
    if (items.length < 100) return undefined;
  }
  return undefined;
}

function ensureQueue(name: string): string {
  const existing = findQueueID(name);
  if (existing) {
    console.log(`provision: queue ${name} exists`);
    return existing;
  }
  console.log(`provision: cf queues create --queue-name ${name}`);
  const r = cf(["queues", "create", "--queue-name", name], true);
  if (!r.ok) fail(`cf queues create failed:\n${r.out}`);
  const created = parseJSON<QueueItem | { result?: QueueItem }>(r.stdout);
  const item = created && "result" in created && created.result ? created.result : (created as QueueItem | undefined);
  if (typeof item?.queue_id === "string" && item.queue_id !== "") return item.queue_id;
  const looked = findQueueID(name);
  if (!looked) fail(`created queue ${name} but could not read its queue ID`);
  return looked;
}

interface TriggerLike {
  type?: unknown;
  pattern?: unknown;
  zone?: unknown;
  name?: unknown;
}

interface BindingLike {
  type?: unknown;
  name?: unknown;
  value?: unknown;
}

interface WorkerLike {
  domains?: unknown[];
  triggers?: TriggerLike[];
  env?: Record<string, BindingLike | false | null | undefined>;
}

interface ConfigLike {
  accountId?: unknown;
  worker?: WorkerLike | ((ctx: { isPreview: boolean; mode: undefined }) => WorkerLike | Promise<WorkerLike>);
}

async function loadConfig(configPath: string): Promise<{ accountId: string; worker: WorkerLike }> {
  if (!(await Bun.file(configPath).exists())) {
    fail(
      `${configPath} not found. Run provision in the folder of the edge Worker download of Settings > Edge delivery, ` +
        `or save the cloudflare.config.ts of that page here.`,
    );
  }
  let raw: unknown;
  try {
    const mod = (await import(Bun.pathToFileURL(configPath).href)) as { default?: unknown };
    raw = mod.default;
    if (typeof raw === "function") raw = await raw({ isPreview: false, mode: undefined });
    else raw = await raw;
  } catch (err) {
    fail(`${configPath} does not load: ${err instanceof Error ? err.message : String(err)}`);
  }
  const cfg = (raw && typeof raw === "object" ? raw : {}) as ConfigLike;
  let worker: unknown = cfg.worker;
  if (typeof worker === "function") worker = await worker({ isPreview: false, mode: undefined });
  else worker = await worker;
  if (!worker || typeof worker !== "object") fail(`${configPath} has no worker configuration.`);
  return {
    accountId: typeof cfg.accountId === "string" ? cfg.accountId : "",
    worker: worker as WorkerLike,
  };
}

async function main(): Promise<void> {
  const path = Bun.argv[2] ?? "cloudflare.config.ts";
  const { accountId, worker } = await loadConfig(path);
  checkLogin(process.env.CLOUDFLARE_ACCOUNT_ID || accountId);

  // Same zone: every fetch trigger is a zone route of its own host (the base URL host, or a
  // repository domain). Custom domains are refused; a route that names a zone domain must match
  // the zone of its host.
  if (Array.isArray(worker.domains) && worker.domains.length > 0) {
    fail("custom domains are not allowed; the Worker must run on routes of the zone.");
  }
  const triggers = Array.isArray(worker.triggers) ? worker.triggers : [];
  const routes = triggers.filter((t) => t && t.type === "fetch");
  if (routes.length === 0) fail("the config has no fetch routes.");
  for (const r of routes) {
    if (typeof r.pattern !== "string" || r.pattern === "") fail("each route needs a pattern.");
    const h = r.pattern.replace(/^https?:\/\//, "").split("/")[0].toLowerCase();
    if (typeof r.zone === "string" && r.zone.includes(".")) {
      const zone = r.zone.toLowerCase();
      if (h !== zone && !h.endsWith("." + zone)) {
        fail(`route ${r.pattern} is not in zone ${zone}: a cross-zone setup breaks the client address.`);
      }
    }
  }

  // Buckets.
  const env = worker.env ?? {};
  const home = env.HOME;
  if (!home || home.type !== "r2" || typeof home.name !== "string" || home.name === "") {
    fail("the config has no HOME bucket.");
  }
  const homeName = home.name;
  if (!cf(["r2", "buckets", "get", homeName], true).ok) {
    fail(`the home bucket ${homeName} does not exist in this Cloudflare account, or your login cannot read it. It is the S3 bucket of the server.`);
  }
  for (const [binding, b] of Object.entries(env)) {
    if (!b || b.type !== "r2" || !binding.startsWith("R2_")) continue;
    const hint = binding.slice(3).toLowerCase();
    if (!HINTS.includes(hint) || typeof b.name !== "string" || b.name === "") {
      fail(`binding ${binding} names no location hint.`);
    }
    if (cf(["r2", "buckets", "get", b.name], true).ok) {
      console.log(`provision: bucket ${b.name} exists`);
      continue;
    }
    run(["r2", "buckets", "create", "--name", b.name, "--location-hint", hint]);
  }

  // Queue.
  const queueFromTrigger = triggers.find((t) => t && t.type === "queue" && typeof t.name === "string")?.name as string | undefined;
  const queueBinding = Object.values(env).find((b): b is BindingLike => !!b && b.type === "queue" && typeof b.name === "string");
  const queue = queueFromTrigger || (queueBinding?.name as string | undefined);
  if (!queue) fail("the config has no queue.");
  const queueID = ensureQueue(queue);

  // Notification rule of the home bucket.
  const prefixBinding = env.PREFIX;
  const raw = prefixBinding && prefixBinding.type === "text" && typeof prefixBinding.value === "string"
    ? prefixBinding.value.replace(/^\/+|\/+$/g, "")
    : "";
  const prefix = (raw === "" ? "" : raw + "/") + "blobs/";
  const rules = cf(["r2", "buckets", "event-notifications", "list", "--bucket-name", homeName], true);
  // A bucket without notification rules answers the list with error 11015, not an empty list.
  const none = !rules.ok && (rules.out.includes("11015") || rules.out.includes("does not exist"));
  if (!rules.ok && !none) fail(`cannot list the notification rules of ${homeName}:\n${rules.out}`);
  if (!none && (rules.out.includes(queueID) || rules.out.includes(queue))) {
    console.log(`provision: the notification rule of ${homeName} to ${queue} exists`);
  } else {
    const payload = JSON.stringify([
      {
        actions: NOTIFY_ACTIONS,
        prefix,
        description: "telesphorepo edge copies",
      },
    ]);
    run([
      "r2", "buckets", "event-notifications", "create", queueID,
      "--bucket-name", homeName,
      "--rules", payload,
    ]);
  }
  console.log("provision: done. Now run `bun run deploy`.");
}

await main();
