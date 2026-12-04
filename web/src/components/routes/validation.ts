/**
 * Route form validation + rewrite preview — mirrors backend rules exactly
 * (mirrors the server-side config validation in internal/config + internal/router).
 */
import { routeListen, type RouteConfig, type TransportConfig } from '@/api/types'

/** Route/transport name constraint (config.NamePattern). */
export const NAME_RE = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/

/**
 * Listen normalization (mirrors config.NormalizeListen):
 * trim whitespace and lowercase ASCII letters; empty stays "" so validation
 * requires an explicit value ("*" or host[:port]).
 */
export function normalizeListen(listen: string): string {
  const s = listen.trim()
  if (s === '' || s === '*') return s
  return s.toLowerCase()
}

/**
 * §6.4 prefix normalization: trim whitespace and remove trailing "/" from
 * non-root prefixes ("/openai/" → "/openai", "/" stays "/").
 */
export function normalizePrefix(prefix: string): string {
  let p = prefix.trim()
  while (p.length > 1 && p.endsWith('/')) p = p.slice(0, -1)
  return p
}

export function validateName(
  name: string,
  routes: RouteConfig[],
  originalName: string | null,
): string | null {
  if (name === '') return 'Name is required.'
  if (!NAME_RE.test(name)) {
    return 'Must start with a letter or digit and contain only letters, digits, ".", "_", "-" (max 64 chars).'
  }
  if (routes.some((r) => r.name === name && r.name !== originalName)) {
    return `A route named "${name}" already exists.`
  }
  return null
}

function isValidIPv4(host: string): boolean {
  const parts = host.split('.')
  if (parts.length !== 4) return false
  return parts.every((p) => {
    if (p === '' || (p.length > 1 && p.startsWith('0'))) return false
    if (!/^\d+$/.test(p)) return false
    const n = Number(p)
    return n >= 0 && n <= 255
  })
}

function isValidDomainOrIPv4(host: string): boolean {
  if (isValidIPv4(host)) return true
  if (host.length > 253) return false
  const labels = host.split('.')
  const last = labels[labels.length - 1] ?? ''
  if (labels.length > 1 && /^\d+$/.test(last)) return false
  return labels.every(
    (label) =>
      label.length > 0 &&
      label.length <= 63 &&
      !label.startsWith('-') &&
      !label.endsWith('-') &&
      /^[a-z0-9-]+$/.test(label),
  )
}

/** Format-only listen check (mirrors config.listenIssues). */
export function listenSyntaxError(raw: string): string | null {
  const listen = normalizeListen(raw)
  if (listen === '') return 'Listen is required (use "*" to match all hosts or host[:port]).'
  if (listen === '*') return null
  if (listen.includes('://')) return 'Listen must be "*" or host[:port], without a URL scheme.'
  if (/[/?#@\s]/.test(listen)) {
    return 'Listen must not contain path, query, fragment, userinfo or whitespace.'
  }
  if (listen.includes('*')) {
    return 'Wildcards are not supported; use "*" to match all hosts or an exact host[:port].'
  }

  let portStr = ''
  let hasPort = false

  if (listen.startsWith('[')) {
    const end = listen.indexOf(']')
    if (end < 0) return 'Unclosed "[" in IPv6 listen host.'
    const inner = listen.slice(1, end)
    if (inner === '' || inner.includes('%')) return 'Invalid bracketed IPv6 literal.'
    try {
      const u = new URL(`http://[${inner}]`)
      if (u.hostname !== `[${inner}]` && !u.hostname.startsWith('[')) {
        return 'Invalid bracketed IPv6 literal.'
      }
    } catch {
      return 'Invalid bracketed IPv6 literal.'
    }
    const rest = listen.slice(end + 1)
    if (rest !== '') {
      if (!rest.startsWith(':')) return `Unexpected "${rest}" after IPv6 literal.`
      hasPort = true
      portStr = rest.slice(1)
    }
  } else {
    const firstColon = listen.indexOf(':')
    let host = listen
    if (firstColon >= 0) {
      if (listen.indexOf(':', firstColon + 1) >= 0) {
        return 'IPv6 listen host must be enclosed in brackets, e.g. "[::1]" or "[::1]:8080".'
      }
      host = listen.slice(0, firstColon)
      portStr = listen.slice(firstColon + 1)
      hasPort = true
    }
    if (host === '') return 'Listen host must not be empty (use "*" to match all hosts).'
    if (host.endsWith('.')) return 'Listen host must not end with ".".'
    if (!isValidDomainOrIPv4(host)) {
      return 'Listen host must be a valid domain name (lowercase ASCII / punycode) or IPv4 address.'
    }
  }

  if (hasPort) {
    if (portStr === '') return 'Port must not be empty after ":".'
    if (portStr.length > 1 && portStr.startsWith('0')) return 'Port must not have leading zeros.'
    if (!/^\d+$/.test(portStr)) return 'Port must be an integer between 1 and 65535.'
    const p = Number(portStr)
    if (p < 1 || p > 65535) return 'Port must be between 1 and 65535.'
  }

  return null
}

export function validateListen(listen: string): string | null {
  return listenSyntaxError(listen)
}

/** Format-only prefix check (no uniqueness) — also used by the preview. */
export function prefixSyntaxError(prefix: string): string | null {
  if (prefix === '') return 'Prefix is required.'
  if (!prefix.startsWith('/')) return 'Prefix must start with "/".'
  if (prefix.includes('?') || prefix.includes('#')) return 'Prefix must not contain "?" or "#".'
  if (prefix !== '/' && prefix.endsWith('/')) {
    return 'Non-root prefix must not end with "/" (trimmed automatically on blur).'
  }
  if (prefix.includes('//')) return 'Prefix must not contain empty "//" segments.'
  if (prefix.split('/').includes('..')) return 'Prefix must not contain ".." segments.'
  return null
}

export function validatePrefix(
  prefix: string,
  listenInput: string,
  match: 'prefix' | 'exact',
  routes: RouteConfig[],
  originalName: string | null,
): string | null {
  const syntax = prefixSyntaxError(prefix)
  if (syntax !== null) return syntax
  const listen = normalizeListen(listenInput)
  const owner = routes.find(
    (r) =>
      r.name !== originalName &&
      routeListen(r) === listen &&
      r.prefix === prefix &&
      (r.match || 'prefix') === match,
  )
  if (owner !== undefined) {
    return listen === '*'
      ? `Prefix "${prefix}" (${match}) on "*" is already used by route "${owner.name}".`
      : `Listen "${listen}" + prefix "${prefix}" (${match}) is already used by route "${owner.name}".`
  }
  return null
}

/**
 * Returns the name of an earlier ENABLED route in `routes` that completely
 * shadows `target` under top-to-bottom first-match evaluation, or null if
 * `target` is still reachable (or disabled).
 */
export function shadowedBy(routes: RouteConfig[], index: number): string | null {
  const target = routes[index]
  if (!target || !target.enabled) return null
  const tListen = routeListen(target)
  const tPrefix = target.prefix
  const tMatch = target.match === 'exact' ? 'exact' : 'prefix'

  for (let i = 0; i < index; i++) {
    const earlier = routes[i]!
    if (!earlier.enabled) continue
    const eListen = routeListen(earlier)
    // Listen coverage: "*" covers every listen; otherwise must equal tListen.
    if (eListen !== '*' && eListen !== tListen) continue

    const ePrefix = earlier.prefix
    const eMatch = earlier.match === 'exact' ? 'exact' : 'prefix'

    if (eMatch === 'exact') {
      // An exact route only shadows an exact route on the identical path.
      if (tMatch === 'exact' && ePrefix === tPrefix) {
        return earlier.name
      }
      continue
    }

    // eMatch === 'prefix': covers "/" (everything) or segment-boundary descendants.
    if (
      ePrefix === '/' ||
      tPrefix === ePrefix ||
      tPrefix.startsWith(`${ePrefix}/`)
    ) {
      return earlier.name
    }
  }
  return null
}

export function validateTarget(target: string, type: 'proxy' | 'static' = 'proxy'): string | null {
  if (type === 'static') return validateStaticTarget(target)
  if (target === '') return 'Target is required.'
  if (target.includes('?')) return 'Target must not contain a query string.'
  if (target.includes('#')) return 'Target must not contain a fragment.'
  let url: URL
  try {
    url = new URL(target)
  } catch {
    return 'Target must be an absolute URL, e.g. https://api.example.com/v1.'
  }
  if (url.protocol !== 'http:' && url.protocol !== 'https:') {
    return 'Target scheme must be http or https.'
  }
  if (url.username !== '' || url.password !== '') return 'Target must not contain userinfo.'
  if (url.hostname === '') return 'Target must include a host.'
  return null
}

/**
 * Filesystem path to a single file (mirrors config.ResolveStaticFilePath).
 * Absolute, or relative to the configuration file's directory on the server.
 * The UI cannot resolve the server baseDir; relative paths are accepted here
 * and validated fully when the server applies the config.
 */
export function validateStaticTarget(target: string): string | null {
  if (target === '') return 'File path is required.'
  if (target.includes('://')) return 'Use a filesystem path, not a URL (no file://).'
  if (target.endsWith('/') || target.endsWith('\\')) {
    return 'Must be a file path, not a directory (no trailing separator).'
  }
  // ".." is allowed (resolved against the config file directory on the server;
  // may leave that directory). Absolute paths already have the same reach.
  return null
}

export function validateTransport(name: string, transports: TransportConfig[]): string | null {
  if (name === '') return 'Transport is required.'
  if (name === 'direct') return null
  if (!transports.some((t) => t.name === name)) return `Transport "${name}" does not exist.`
  return null
}

export interface PreviewMapping {
  from: string
  to: string
}

/**
 * Example request mapping for the editor preview (PRD §19.3), following the
 * rewrite semantics of internal/router (§8): base = target path with trailing
 * "/" trimmed; rest = path minus prefix when strip_prefix (root "/" strips
 * nothing); final = base + rest, or "/" when empty.
 */
export function previewMapping(
  prefixInput: string,
  target: string,
  stripPrefix: boolean,
  type: 'proxy' | 'static' = 'proxy',
  match: 'prefix' | 'exact' = 'prefix',
  listenInput = '*',
): PreviewMapping | null {
  const listen = normalizeListen(listenInput)
  if (listenSyntaxError(listen) !== null) return null
  const prefix = normalizePrefix(prefixInput)
  if (prefixSyntaxError(prefix) !== null) return null
  if (validateTarget(target.trim(), type) !== null) return null

  // Exact routes only ever see their literal prefix, so that IS the example.
  const literalOnly = type === 'static' || match === 'exact'
  const example = literalOnly ? (prefix === '/' ? '/' : prefix) : '/chat/completions'
  const fromPath = literalOnly ? example : prefix === '/' ? example : `${prefix}${example}`
  const from = listen === '*' ? fromPath : `${listen}${fromPath}`

  if (type === 'static') {
    return { from, to: `file ${target.trim()}` }
  }

  const url = new URL(target.trim())
  // Mirror internal/router: base := target path with trailing "/" trimmed once.
  let base = url.pathname
  if (base.endsWith('/')) base = base.slice(0, -1)
  const rest = stripPrefix && prefix !== '/' ? fromPath.slice(prefix.length) : fromPath
  let final = `${base}${rest}`
  if (final === '') final = '/'

  return { from, to: `${url.protocol}//${url.host}${final}` }
}
