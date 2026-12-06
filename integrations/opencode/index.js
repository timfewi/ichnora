import { isAbsolute } from "node:path"

const MAX_INPUT_BYTES = 64 * 1024
const MAX_REPLY_BYTES = 16 * 1024
const MAX_CONTEXT_BYTES = 4 * 1024
const RECALL_TIMEOUT_MS = 2500
const PENDING_TTL_MS = 30_000
const MAX_PENDING = 32

function validCommand(command) {
  return (
    Array.isArray(command) &&
    command.length > 0 &&
    command.every((arg) => typeof arg === "string" && !arg.includes("\0")) &&
    isAbsolute(command[0])
  )
}

async function readContext(reader, exited) {
  const bytes = new Uint8Array(MAX_REPLY_BYTES)
  let length = 0
  for (;;) {
    const { done, value } = await reader.read()
    if (done) break
    if (length + value.byteLength > bytes.length) return
    bytes.set(value, length)
    length += value.byteLength
  }
  if ((await exited) !== 0) return
  const text = new TextDecoder("utf-8", { fatal: true }).decode(bytes.subarray(0, length))
  const reply = JSON.parse(text)
  const context = reply?.context
  if (typeof context === "string" && Buffer.byteLength(context) <= MAX_CONTEXT_BYTES && context.trim()) {
    return context
  }
}

async function recall(command, cwd, query) {
  if (query.length > MAX_INPUT_BYTES || !query.trim()) return
  const input = JSON.stringify({ query }) + "\n"
  if (Buffer.byteLength(input) > MAX_INPUT_BYTES) return

  try {
    const child = Bun.spawn(command, { cwd, env: {}, stdin: new Blob([input]), stdout: "pipe", stderr: "ignore" })
    const reader = child.stdout.getReader()
    let timer
    const deadline = new Promise((resolve) => {
      timer = setTimeout(resolve, RECALL_TIMEOUT_MS)
    })
    try {
      return await Promise.race([readContext(reader, child.exited), deadline])
    } finally {
      clearTimeout(timer)
      if (child.exitCode === null && child.signalCode === null) child.kill("SIGKILL")
      void reader.cancel().catch(() => {})
    }
  } catch {
    return undefined
  }
}

export default {
  id: "ichnora-recall",
  async setup({ options, location, session }) {
    if (!validCommand(options.command) || !isAbsolute(location.directory)) return
    const command = [...options.command]
    const { directory, project } = location
    const pending = new Map()

    function forget(key) {
      clearTimeout(pending.get(key)?.expiry)
      pending.delete(key)
    }

    await session.hook("prompt", async ({ sessionID, messageID, prompt }) => {
      const key = JSON.stringify([sessionID, messageID])
      if (pending.size >= MAX_PENDING || pending.has(key)) return
      const entry = { expiry: setTimeout(() => forget(key), PENDING_TTL_MS).unref(), context: undefined }
      pending.set(key, entry)
      try {
        const info = await session.get({ sessionID })
        if (
          info.parentID !== undefined ||
          info.projectID !== project.id ||
          info.location.directory !== directory ||
          pending.get(key) !== entry
        ) return
        entry.context = await recall(command, directory, prompt.text)
      } catch {
        return
      } finally {
        if (pending.get(key) === entry && !entry.context) forget(key)
      }
    })

    await session.hook("context", ({ sessionID, messages }) => {
      if (pending.size === 0) return
      const index = messages.findLastIndex((message) => message.role === "user")
      const latest = messages[index]
      if (!latest?.id) return
      const key = JSON.stringify([sessionID, latest.id])
      const entry = pending.get(key)
      if (!entry?.context) return
      forget(key)
      messages[index] = { ...latest, content: [...latest.content, { type: "text", text: entry.context }] }
    })

    return () => {
      for (const key of pending.keys()) forget(key)
    }
  },
}
