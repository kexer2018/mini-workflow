#!/usr/bin/env node
// Minimal default-deny HTTP/HTTPS CONNECT egress proxy for DSH sandboxes.
// Runs as a per-run sidecar attached to an internal Docker network and a
// normal bridge network. The agent container has no direct external route.
import http from 'node:http';
import net from 'node:net';
import dns from 'node:dns/promises';

function parseArgs(argv) {
  const out = { port: 3128, allow: [], allowPrivate: false };
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    if (arg === '--allow-private') {
      out.allowPrivate = true;
    } else if (arg === '--port') {
      out.port = Number(argv[++i] || 3128);
    } else if (arg.startsWith('--port=')) {
      out.port = Number(arg.slice('--port='.length));
    } else if (arg === '--allow') {
      out.allow = String(argv[++i] || '').split(',').map((s) => s.trim()).filter(Boolean);
    } else if (arg.startsWith('--allow=')) {
      out.allow = arg.slice('--allow='.length).split(',').map((s) => s.trim()).filter(Boolean);
    }
  }
  return out;
}

function splitHostPort(raw, defaultPort) {
  let value = String(raw || '').trim();
  if (!value) return null;
  if (value.startsWith('[')) {
    const end = value.indexOf(']');
    if (end < 0) return null;
    const host = value.slice(1, end);
    const rest = value.slice(end + 1);
    if (rest.startsWith(':')) {
      const port = Number(rest.slice(1));
      if (!Number.isInteger(port) || port <= 0 || port > 65535) return null;
      return { host, port };
    }
    return { host, port: defaultPort };
  }
  const idx = value.lastIndexOf(':');
  if (idx < 0) return { host: value, port: defaultPort };
  const host = value.slice(0, idx);
  const portText = value.slice(idx + 1);
  if (!host || !/^\d+$/.test(portText)) return null;
  const port = Number(portText);
  if (!Number.isInteger(port) || port <= 0 || port > 65535) return null;
  return { host, port };
}

function normalizeHost(host) {
  return String(host || '').trim().toLowerCase().replace(/\.$/, '');
}

const args = parseArgs(process.argv.slice(2));
if (!Number.isInteger(args.port) || args.port <= 0 || args.port > 65535) {
  console.error('invalid --port');
  process.exit(2);
}
if (args.allow.length === 0) {
  console.error('egress proxy requires --allow host:port,...');
  process.exit(2);
}

const allow = new Map();
for (const rawRule of args.allow) {
  const parsed = splitHostPort(rawRule, 443);
  if (!parsed) {
    console.error('invalid allow rule:', rawRule);
    process.exit(2);
  }
  const host = normalizeHost(parsed.host);
  if (!allow.has(host)) allow.set(host, new Set());
  allow.get(host).add(parsed.port);
}

function ipv4Parts(ip) {
  const parts = ip.split('.').map(Number);
  if (parts.length !== 4 || parts.some((n) => !Number.isInteger(n) || n < 0 || n > 255)) return null;
  return parts;
}

function isPrivateIPv4(ip) {
  const p = ipv4Parts(ip);
  if (!p) return true;
  const [a, b] = p;
  return (
    a === 0 || a === 10 || a === 127 ||
    (a === 100 && b >= 64 && b <= 127) ||
    (a === 169 && b === 254) ||
    (a === 172 && b >= 16 && b <= 31) ||
    (a === 192 && b === 168) ||
    (a === 198 && (b === 18 || b === 19)) ||
    a >= 224
  );
}

function isPrivateIPv6(ip) {
  const lower = ip.toLowerCase();
  if (lower === '::' || lower === '::1') return true;
  if (lower.startsWith('::ffff:')) {
    const v4 = lower.slice('::ffff:'.length);
    if (/^\d+\.\d+\.\d+\.\d+$/.test(v4)) return isPrivateIPv4(v4);
  }
  if (lower.startsWith('fc') || lower.startsWith('fd') || lower.startsWith('fe8') || lower.startsWith('fe9') ||
      lower.startsWith('fea') || lower.startsWith('feb') || lower.startsWith('ff')) return true;
  return false;
}

function isPrivateAddress(ip) {
  if (net.isIPv4(ip)) return isPrivateIPv4(ip);
  if (net.isIPv6(ip)) return isPrivateIPv6(ip);
  return true;
}

function isMetadataAddress(ip) {
  const lower = ip.toLowerCase();
  return lower === '169.254.169.254' || lower === 'fd00:ec2::254' || lower === '100.100.100.200';
}

function deny(reason, host, port, socket = null) {
  console.error(JSON.stringify({ event: 'egress.denied', host, port, reason }));
  if (socket) {
    socket.end(`HTTP/1.1 403 Forbidden\r\nContent-Type: text/plain\r\nConnection: close\r\n\r\nEgress denied: ${reason}\n`);
  }
}

async function resolveAllowed(rawHost, port) {
  let host = normalizeHost(rawHost);
  if (host.startsWith('[') && host.endsWith(']')) host = host.slice(1, -1);
  if (!host) return { ok: false, reason: 'invalid_host' };
  if (net.isIP(host) !== 0) return { ok: false, reason: 'ip_literal_blocked' };
  const ports = allow.get(host);
  if (!ports || !ports.has(port)) return { ok: false, reason: 'not_allowlisted' };
  let records;
  try {
    records = await dns.lookup(host, { all: true, verbatim: true });
  } catch {
    return { ok: false, reason: 'dns_failed' };
  }
  const addresses = (records || []).map((r) => r.address).filter(Boolean);
  if (addresses.length === 0) return { ok: false, reason: 'dns_empty' };
  const usable = [];
  for (const addr of addresses) {
    if (isMetadataAddress(addr)) return { ok: false, reason: 'metadata_ip_blocked' };
    if (isPrivateAddress(addr) && !args.allowPrivate) return { ok: false, reason: 'private_ip_blocked' };
    usable.push(addr);
  }
  return { ok: true, address: usable[0], host };
}

const server = http.createServer((req, res) => {
  let target;
  try {
    target = new URL(req.url);
  } catch {
    res.writeHead(400, { 'Content-Type': 'text/plain' });
    res.end('Bad Request\n');
    return;
  }
  if (target.protocol !== 'http:') {
    res.writeHead(400, { 'Content-Type': 'text/plain' });
    res.end('Only HTTP proxy requests are supported; use CONNECT for HTTPS\n');
    return;
  }
  const port = target.port ? Number(target.port) : 80;
  resolveAllowed(target.hostname, port).then((decision) => {
    if (!decision.ok) {
      console.error(JSON.stringify({ event: 'egress.denied', host: target.hostname, port, reason: decision.reason }));
      res.writeHead(403, { 'Content-Type': 'text/plain' });
      res.end(`Egress denied: ${decision.reason}\n`);
      return;
    }
    const headers = { ...req.headers };
    delete headers['proxy-connection'];
    delete headers['proxy-authorization'];
    headers.host = target.host;
    const upstream = http.request({
      host: decision.address,
      port,
      method: req.method,
      path: (target.pathname || '/') + (target.search || ''),
      headers,
      setHost: false,
    }, (upRes) => {
      res.writeHead(upRes.statusCode || 502, upRes.headers);
      upRes.pipe(res);
    });
    upstream.setTimeout(120000, () => upstream.destroy(new Error('upstream timeout')));
    upstream.on('error', () => {
      if (!res.headersSent) res.writeHead(502, { 'Content-Type': 'text/plain' });
      res.end('Bad Gateway\n');
    });
    req.pipe(upstream);
  }).catch(() => {
    if (!res.headersSent) res.writeHead(500, { 'Content-Type': 'text/plain' });
    res.end('Proxy Error\n');
  });
});

server.on('connect', (req, clientSocket, head) => {
  clientSocket.on('error', () => {});
  const parsed = splitHostPort(req.url, 443);
  if (!parsed) {
    deny('invalid_target', String(req.url || ''), 0, clientSocket);
    return;
  }
  resolveAllowed(parsed.host, parsed.port).then((decision) => {
    if (!decision.ok) {
      deny(decision.reason, parsed.host, parsed.port, clientSocket);
      return;
    }
    const upstream = net.connect({ host: decision.address, port: parsed.port }, () => {
      clientSocket.write('HTTP/1.1 200 Connection Established\r\n\r\n');
      if (head && head.length) upstream.write(head);
      upstream.pipe(clientSocket);
      clientSocket.pipe(upstream);
    });
    upstream.setTimeout(300000, () => upstream.destroy());
    upstream.on('error', () => {
      if (clientSocket.writable) {
        clientSocket.end('HTTP/1.1 502 Bad Gateway\r\nConnection: close\r\n\r\n');
      }
    });
    upstream.on('close', () => clientSocket.destroy());
    clientSocket.on('close', () => upstream.destroy());
  }).catch(() => {
    deny('proxy_error', parsed.host, parsed.port, clientSocket);
  });
});

server.on('clientError', (_err, socket) => {
  try {
    socket.end('HTTP/1.1 400 Bad Request\r\nConnection: close\r\n\r\n');
  } catch {}
});

server.listen(args.port, '0.0.0.0', () => {
  console.log(JSON.stringify({ event: 'egress.proxy.started', port: args.port, rules: args.allow.length, allowPrivate: args.allowPrivate }));
});
