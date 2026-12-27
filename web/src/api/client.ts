// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

// ApiError is a failed API call. status 0 with code "network" means no
// answer: the network failed or the 20 s timeout ran out.
export class ApiError extends Error {
  status: number;
  code: string; // the body's "error"
  body: unknown;
  retryAfter?: number; // seconds, from Retry-After

  constructor(status: number, code: string, body?: unknown, retryAfter?: number) {
    super(`${status} ${code}`);
    this.name = 'ApiError';
    this.status = status;
    this.code = code;
    this.body = body;
    this.retryAfter = retryAfter;
  }

  // ownStatus is the status when alertdesk itself answered, else 0. A proxy in
  // front that answers in its place, say while it reloads, sends none of its
  // error codes: a 404 of that one does not tell that there is no such thing.
  get ownStatus(): number {
    return this.code === '' ? 0 : this.status;
  }
}

const timeoutMs = 20_000;
const loginPath = '/api/v1/auth/login';

let unauthorized: (() => void) | undefined;

// onUnauthorized makes fn the one callback for a 401 from any call but the
// login itself, and returns a function that removes it.
export function onUnauthorized(fn: () => void): () => void {
  unauthorized = fn;
  return () => {
    if (unauthorized === fn) {
      unauthorized = undefined;
    }
  };
}

async function request<T>(method: string, path: string, body?: unknown, signal?: AbortSignal): Promise<T> {
  const timeout = AbortSignal.timeout(timeoutMs);
  const abort = signal ? AbortSignal.any([signal, timeout]) : timeout;
  let res: Response;
  try {
    res = await fetch(path, {
      method,
      headers: body === undefined ? undefined : { 'Content-Type': 'application/json' },
      body: body === undefined ? undefined : JSON.stringify(body),
      signal: abort,
    });
  } catch (e) {
    // fetch rejects with a TypeError when the network fails and with a
    // DOMException when aborted; anything else is a bug and stays loud.
    if (e instanceof TypeError || e instanceof DOMException) {
      throw new ApiError(0, 'network');
    }
    throw e;
  }
  if (res.status === 204) {
    return undefined as T;
  }
  const data: unknown = await res.json().catch(() => undefined);
  if (res.ok && data !== undefined) {
    return data as T;
  }
  if (res.ok && abort.aborted) {
    throw new ApiError(0, 'network'); // the body was cut off
  }
  if (res.status === 401 && path !== loginPath) {
    unauthorized?.();
  }
  const code = (data as { error?: unknown } | undefined)?.error;
  const retry = Number.parseInt(res.headers.get('Retry-After') ?? '', 10);
  throw new ApiError(res.status, typeof code === 'string' ? code : '', data, Number.isNaN(retry) ? undefined : retry);
}

// getJSON fetches path and returns its JSON body.
export function getJSON<T>(path: string, signal?: AbortSignal): Promise<T> {
  return request<T>('GET', path, undefined, signal);
}

// sendJSON sends body as JSON and returns the JSON answer, undefined for 204.
export function sendJSON<T>(method: 'POST' | 'DELETE', path: string, body?: unknown): Promise<T> {
  return request<T>(method, path, body);
}
