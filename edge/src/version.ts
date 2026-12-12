// VERSION is the server version that this Worker was built with, for people (the status and the
// check show it): defined by vite.config.ts from TELESPHOREPO_VERSION or from
// `export const telesphorepoVersion` in the server's cloudflare.config.ts. A build without it is
// "dev", like a server binary built without -X main.version. Whether the Worker serves depends on
// its features (features.ts), never on this.
declare const TELESPHOREPO_VERSION: string | undefined;

export const VERSION: string = typeof TELESPHOREPO_VERSION === "string" ? TELESPHOREPO_VERSION : "dev";
