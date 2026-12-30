export class ApiError extends Error {
  status: number;
  code: string;
  details?: unknown;

  constructor(status: number, code: string, message: string, details?: unknown) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.code = code;
    this.details = details;
  }
}

let csrfToken = '';

export function setCsrfToken(token: string) {
  csrfToken = token;
}

type ApiOptions = {
	method?: string;
	body?: unknown;
	formData?: FormData;
	headers?: Record<string, string>;
	idempotencyKey?: string;
	noAuthRedirect?: boolean;
};

function errorMessage(payload: unknown, fallback: string): { code: string; message: string; details?: unknown } {
  if (payload && typeof payload === 'object') {
    const obj = payload as Record<string, unknown>;
    const code = typeof obj.code === 'string' ? obj.code : 'UNKNOWN_ERROR';
    const message = typeof obj.message === 'string' ? obj.message : fallback;
    return { code, message, details: obj.details };
  }
  return { code: 'UNKNOWN_ERROR', message: fallback };
}

export async function api<T>(path: string, options: ApiOptions = {}): Promise<T> {
  const method = (options.method || 'GET').toUpperCase();
  const headers: Record<string, string> = { ...(options.headers || {}) };
  let body: BodyInit | undefined;
  if (options.formData) {
    body = options.formData;
  } else if (options.body !== undefined) {
    headers['Content-Type'] = 'application/json';
    body = JSON.stringify(options.body);
  }
  if (method !== 'GET' && method !== 'HEAD') {
    if (csrfToken) headers['X-CSRF-Token'] = csrfToken;
    if (options.idempotencyKey) headers['Idempotency-Key'] = options.idempotencyKey;
  }
  let res: Response;
  try {
    res = await fetch(path, { method, headers, body, credentials: 'same-origin' });
  } catch {
    throw new ApiError(0, 'NETWORK_ERROR', '网络请求失败,请检查后端服务是否运行');
  }
  if (res.status === 204) {
    return undefined as T;
  }
  const text = await res.text();
  let payload: unknown = null;
  if (text) {
    try {
      payload = JSON.parse(text);
    } catch {
      payload = null;
    }
  }
  if (!res.ok) {
    const { code, message, details } = errorMessage(payload, `请求失败(${res.status})`);
		if (res.status === 401 && !options.noAuthRedirect && !path.startsWith('/api/auth/')) {
			const ret = encodeURIComponent(window.location.pathname + window.location.search);
			if (window.location.pathname !== '/login') window.location.assign(`/login?next=${ret}`);
		}
    throw new ApiError(res.status, code, message, details);
  }
  return payload as T;
}

export function errorText(err: unknown): string {
  if (err instanceof ApiError) return err.message;
  if (err instanceof Error) return err.message;
  return '操作失败,请稍后重试';
}

export function uidempotencyKey(): string {
  if (typeof crypto !== 'undefined' && crypto.randomUUID) return crypto.randomUUID();
  return `idem-${Date.now()}-${Math.random().toString(36).slice(2)}`;
}
