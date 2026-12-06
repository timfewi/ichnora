import { afterEach, expect, test } from "bun:test"
import { mkdtemp, rm } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join } from "node:path"
import plugin from "./index.js"

const dirs = []
const cleanups = []
const fixtureCode = `
const [mode, arg] = Bun.argv.slice(1)
const req = JSON.parse(await Bun.stdin.text())
if (Object.keys(req).join() !== "query") process.exit(1)
if (mode === "hang") await Bun.sleep(60_000)
if (mode === "invalid") {
  console.log("not-json")
} else if (mode === "exit") {
  console.log(JSON.stringify({ context: "must not be used" }))
  process.exit(1)
} else if (mode === "type") {
  console.log(JSON.stringify({ context: ["must not be used"] }))
} else if (mode === "overflow") {
  console.log(JSON.stringify({ context: "x".repeat(20_000) }))
} else {
  await Bun.write("invoked", req.query)
  console.log(JSON.stringify({ context: [process.cwd(), req.query, arg].join(" | ") }))
}
`

async function install(mode = "ok", override = {}) {
  const directory = await mkdtemp(join(tmpdir(), "ichnora-recall-test-"))
  dirs.push(directory)
  const projectID = "project"
  const hooks = new Map()
  const arg = "$(touch NOT-A-SHELL)"
  const variants = {
    root: { projectID, location: { directory } },
    other: { projectID, location: { directory } },
    child: { parentID: "root", projectID, location: { directory } },
    moved: { projectID, location: { directory: "/wrong-workspace" } },
  }
  const cleanup = await plugin.setup({
    options: { command: [process.execPath, "-e", fixtureCode, mode, arg] },
    location: { directory, project: { id: projectID } },
    session: {
      hook: async (name, callback) => hooks.set(name, callback),
      get: async ({ sessionID }) => variants[sessionID],
    },
    ...override,
  })
  if (cleanup) cleanups.push(cleanup)
  return { hooks, directory, arg }
}

function prompt(hooks, sessionID, messageID, text) {
  return hooks.get("prompt")({
    sessionID,
    messageID,
    prompt: Object.freeze({ text, files: Object.freeze([{ uri: "file:///not-sent" }]) }),
    metadata: Object.freeze({ cwd: "/not-the-workspace" }),
  })
}

function context(hooks, sessionID, ...messageIDs) {
  const originalContent = Object.freeze([Object.freeze({ type: "text", text: "original user message" })])
  const messages = messageIDs.map((id) => Object.freeze({ id, role: "user", content: originalContent }))
  const originalMessages = messages.slice()
  const system = Object.freeze([{ type: "text", text: "existing system" }])
  hooks.get("context")({ sessionID, messages, system })
  expect(messages.slice(0, -1)).toEqual(originalMessages.slice(0, -1))
  expect(messages.at(-1)?.content.slice(0, 1)).toEqual(originalContent)
  return messages.at(-1)?.content.slice(1).map((part) => part.text) ?? []
}

afterEach(async () => {
  for (const cleanup of cleanups.splice(0)) cleanup()
  for (const dir of dirs.splice(0)) await rm(dir, { recursive: true, force: true })
})

test("recalls only the original prompt text and consumes the matching root request once", async () => {
  const { hooks, directory, arg } = await install()
  const text = "  $(touch NOT-A-SHELL) \n é  "
  await prompt(hooks, "root", "one", text)
  expect([...hooks.keys()]).toEqual(["prompt", "context"])
  expect(context(hooks, "other", "one")).toEqual([])
  expect(context(hooks, "child", "one")).toEqual([])
  expect(context(hooks, "root", "one", "unrelated")).toEqual([])
  expect(context(hooks, "root", "one", undefined)).toEqual([])
  expect(context(hooks, "root", "one")).toEqual([[directory, text, arg].join(" | ")])
  expect(context(hooks, "root", "one")).toEqual([])
  expect(await Bun.file(join(directory, "invoked")).text()).toBe(text)
  expect(await Bun.file(join(directory, "NOT-A-SHELL")).exists()).toBe(false)
})

test("preserves per-message and per-session isolation when prompts overlap", async () => {
  const { hooks, directory, arg } = await install()
  await Promise.all([
    prompt(hooks, "root", "shared-id", "root query"),
    prompt(hooks, "root", "next", "later query"),
    prompt(hooks, "other", "shared-id", "other query"),
  ])
  expect(context(hooks, "root", "shared-id", "next")).toEqual([[directory, "later query", arg].join(" | ")])
  expect(context(hooks, "other", "shared-id")).toEqual([[directory, "other query", arg].join(" | ")])
  expect(context(hooks, "root", "shared-id")).toEqual([[directory, "root query", arg].join(" | ")])
})

test("does not run recall for child sessions, mismatched locations, blank or oversized input", async () => {
  const { hooks, directory } = await install()
  for (const [session, text] of [["child", "child"], ["moved", "moved"], ["root", "  "], ["root", "é".repeat(40_000)]]) {
    await prompt(hooks, session, "one", text)
    expect(context(hooks, session, "one")).toEqual([])
  }
  expect(await Bun.file(join(directory, "invoked")).exists()).toBe(false)
})

test("missing configuration and relative executables do not enable recall", async () => {
  for (const command of [undefined, ["ichnora", "recall"], [process.execPath, 1]]) {
    const { hooks } = await install("ok", { options: { command } })
    expect(hooks.size).toBe(0)
  }
})

test("fails open on invalid, excessive, nonzero, or timed-out replies", async () => {
  for (const mode of ["invalid", "type", "exit", "overflow", "hang"]) {
    const { hooks } = await install(mode)
    await prompt(hooks, "root", "one", "test")
    expect(context(hooks, "root", "one")).toEqual([])
  }
})
