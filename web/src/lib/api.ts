import type {
  DeltaMessage,
  FetchEventsResult,
  MeResponse,
  SessionResponse,
} from "../types/protocol";

const API_BASE_URL = (import.meta.env.VITE_API_URL || "http://localhost:8080").replace(/\/+$/, "");

export function getApiBaseUrl(): string {
  return API_BASE_URL;
}

export async function checkHealth(signal?: AbortSignal): Promise<boolean> {
  const res = await fetch(`${API_BASE_URL}/healthz`, { method: "GET", signal });
  if (!res.ok) return false;
  const data = (await res.json()) as { status?: string };
  return data.status === "ok";
}

export async function createSession(signal?: AbortSignal): Promise<SessionResponse> {
  const res = await fetch(`${API_BASE_URL}/api/session`, {
    method: "POST",
    signal,
  });
  if (!res.ok) {
    const body = (await res.json().catch(() => null)) as { error?: string } | null;
    throw new Error(body?.error || `Failed to create session (${res.status})`);
  }
  return (await res.json()) as SessionResponse;
}

export async function updateDisplayName(
  token: string,
  displayName: string,
  signal?: AbortSignal,
): Promise<MeResponse> {
  const res = await fetch(`${API_BASE_URL}/api/me`, {
    method: "PATCH",
    headers: {
      "Content-Type": "application/json",
      Authorization: `Bearer ${token}`,
    },
    body: JSON.stringify({ displayName }),
    signal,
  });
  if (!res.ok) {
    const body = (await res.json().catch(() => null)) as { error?: string } | null;
    const err = new Error(body?.error || `Failed to update name (${res.status})`);
    (err as Error & { status?: number }).status = res.status;
    throw err;
  }
  return (await res.json()) as MeResponse;
}

export async function fetchEventsSince(
  sinceSeq: number,
  signal?: AbortSignal,
): Promise<FetchEventsResult> {
  const res = await fetch(`${API_BASE_URL}/api/events?since=${encodeURIComponent(sinceSeq)}`, {
    method: "GET",
    signal,
  });
  if (res.status === 410) {
    const body = (await res.json().catch(() => null)) as { currentSeq?: number } | null;
    return {
      resyncRequired: true,
      currentSeq: typeof body?.currentSeq === "number" ? body.currentSeq : sinceSeq,
    };
  }
  if (!res.ok) {
    throw new Error(`Failed to fetch events (${res.status})`);
  }
  const data = (await res.json()) as {
    currentSeq: number;
    serverTimeMs: number;
    events: DeltaMessage[];
  };
  return {
    resyncRequired: false,
    currentSeq: data.currentSeq,
    serverTimeMs: data.serverTimeMs,
    events: Array.isArray(data.events) ? data.events : [],
  };
}
