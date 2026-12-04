export const PROBE = 0x736c6331

const EAGAIN = 6
const EINPROGRESS = 26
const EACCES = 2
const EINVAL = 28
const EIO = 29
const ENOSYS = 52
const decoder = new TextDecoder()

export function loopbackHost (host) {
  if (host === 'localhost') return '127.0.0.1'
  return /^127\.\d{1,3}\.\d{1,3}\.\d{1,3}$/.test(host) ? host : null
}

function imports (ctx, wrap) {
  const bytes = () => new Uint8Array(ctx.memory().buffer)
  const view = (pointer, size) => bytes().subarray(pointer >>> 0, (pointer >>> 0) + (size >>> 0))
  const fail = error => {
    if (typeof error?.code !== 'string') throw error
    return -(ctx.errno(error) || EIO)
  }

  function * connect (pointer, size, port) {
    const host = loopbackHost(decoder.decode(view(pointer, size).slice()))
    if (host === null) return -EACCES
    if (!Number.isInteger(port) || port < 1 || port > 65535) return -EINVAL
    if (typeof ctx.net?.connect !== 'function') return -ENOSYS
    return yield ctx.net.connect({ host, port, nonblock: true })
  }

  function * connected (fd, timeoutMs) {
    let state = yield ctx.net.ready(fd)
    if (state === EINPROGRESS) {
      yield ctx.syscall({ op: 'fd-select', read: [], write: [fd], timeoutMs })
      state = yield ctx.net.ready(fd)
    }
    if (state === EINPROGRESS) return -EAGAIN
    return state === 0 ? 0 : -(Number(state) || EIO)
  }

  function * read (fd, pointer, size, timeoutMs) {
    if (timeoutMs >= 0) {
      const ready = yield ctx.syscall({ op: 'fd-select', read: [fd], write: [], timeoutMs })
      if (!ready?.read?.length) return -EAGAIN
    }
    const chunk = yield ctx.syscall({ op: 'fd-read', fd, max: size >>> 0 })
    if (!(chunk instanceof Uint8Array) || chunk.length === 0) return 0
    bytes().set(chunk, pointer >>> 0)
    return chunk.length
  }

  function * write (fd, pointer, size, timeoutMs) {
    const body = view(pointer, size).slice()
    const ready = yield ctx.syscall({ op: 'fd-select', read: [], write: [fd], timeoutMs })
    if (!ready?.write?.length) return -EAGAIN
    return Number(yield ctx.syscall({ op: 'fd-write', fd, body, nonblock: true })) || 0
  }

  function * close (fd) {
    yield ctx.syscall({ op: 'fd-close', fd })
    return 0
  }

  const ops = { connect, connected, read, write, close }
  return { slicc_host: { probe: () => PROBE, ...Object.fromEntries(Object.entries(ops).map(([name, op]) => [name, wrap(op, fail)])) } }
}

export function createImports (ctx) {
  return imports(ctx, (op, fail) => (...args) => {
    try {
      const calls = op(...args)
      let next = calls.next()
      while (!next.done) next = calls.next(next.value)
      return next.value
    } catch (error) { return fail(error) }
  })
}

export function createAsyncImports (ctx) {
  return imports(ctx, (op, fail) => async (...args) => {
    try {
      const calls = op(...args)
      let next = calls.next()
      while (!next.done) next = calls.next(await next.value)
      return next.value
    } catch (error) { return fail(error) }
  })
}
