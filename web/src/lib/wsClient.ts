import { createSession, fetchEventsSince, updateDisplayName } from "./api";
import type {
  AuthErrorMessage,
  AuthOKMessage,
  ClientMessage,
  ServerMessage,
  User,
} from "../types/protocol";
import type { BoardStore } from "../state/boardStore";

const WS_URL = (import.meta.env.VITE_WS_URL || "ws://localhost:8080/ws").replace(/\/+$/, "");
const TOKEN_STORAGE_KEY = "turf_session_token";
const PING_INTERVAL_MS = 20_000;
const AUTH_TIMEOUT_MS = 5_000;
const RECONNECT_BASE_MS = 250;
const RECONNECT_MAX_MS = 5_000;

interface AuthWaiter {
  resolve: (user: User) => void;
  reject: (err: Error) => void;
  timer: ReturnType<typeof setTimeout>;
}

export class WSClient {
  private store: BoardStore;
  private socket: WebSocket | null = null;
  private token: string | null = null;
  private disposed = false;
  private hasConnectedOnce = false;
  private reconnectAttempts = 0;
  private reconnectTimer: ReturnType<typeof setTimeout> | null = null;
  private pingTimer: ReturnType<typeof setInterval> | null = null;

  private sessionInFlight: Promise<string> | null = null;
  private authInFlight: Promise<User> | null = null;
  private authWaiter: AuthWaiter | null = null;

  private catchingUp = false;
  private catchupTargetSeq = -1;

  constructor(store: BoardStore) {
    this.store = store;
    this.token = loadSavedToken();
    this.store.setGapHandler((sinceSeq) => {
      void this.catchUp(sinceSeq);
    });
  }

  start(): void {
    if (this.disposed) return;
    document.addEventListener("visibilitychange", this.handleVisibilityChange);
    this.connect();
  }

  dispose(): void {
    this.disposed = true;
    document.removeEventListener("visibilitychange", this.handleVisibilityChange);
    this.store.setGapHandler(null);
    this.clearReconnectTimer();
    this.stopPingTimer();
    this.rejectAuthWaiter(new Error("WebSocket client disposed"));
    if (this.socket) {
      this.socket.onopen = null;
      this.socket.onmessage = null;
      this.socket.onclose = null;
      this.socket.onerror = null;
      this.socket.close(1000, "unmount");
      this.socket = null;
    }
  }

  private connect(): void {
    if (this.disposed) return;
    this.clearReconnectTimer();

    if (this.hasConnectedOnce) {
      this.store.setConnectionState("reconnecting");
    } else {
      this.store.setConnectionState("connecting");
    }

    let ws: WebSocket;
    try {
      ws = new WebSocket(WS_URL);
    } catch {
      this.scheduleReconnect();
      return;
    }
    this.socket = ws;

    ws.onopen = () => {
      if (this.disposed || this.socket !== ws) return;
      this.reconnectAttempts = 0;
      this.hasConnectedOnce = true;
      this.startPingTimer();
    };

    ws.onmessage = (event) => {
      if (this.disposed || this.socket !== ws) return;
      if (typeof event.data !== "string") return;
      let msg: ServerMessage;
      try {
        msg = JSON.parse(event.data) as ServerMessage;
      } catch {
        return;
      }
      this.handleMessage(msg);
    };

    ws.onerror = () => {
      // onclose handles reconnect transition cleanly
    };

    ws.onclose = () => {
      if (this.disposed || this.socket !== ws) return;
      this.socket = null;
      this.stopPingTimer();
      this.rejectAuthWaiter(new Error("Connection closed"));
      if (this.store.authState === "authenticating") {
        this.store.setAuthState("spectator");
      }
      this.store.setConnectionState(this.hasConnectedOnce ? "reconnecting" : "offline");
      this.scheduleReconnect();
    };
  }

  private forceReconnect(): void {
    this.clearReconnectTimer();
    this.stopPingTimer();
    if (this.socket) {
      const old = this.socket;
      this.socket = null;
      old.onopen = null;
      old.onmessage = null;
      old.onclose = null;
      old.onerror = null;
      old.close(1000, "resync");
    }
    this.store.clearAllPending();
    this.connect();
  }

  private scheduleReconnect(): void {
    if (this.disposed || this.reconnectTimer !== null) return;
    const base = Math.min(RECONNECT_BASE_MS * Math.pow(2, this.reconnectAttempts), RECONNECT_MAX_MS);
    const jitter = Math.floor(Math.random() * (base * 0.4));
    this.reconnectAttempts += 1;
    this.reconnectTimer = setTimeout(() => {
      this.reconnectTimer = null;
      this.connect();
    }, base + jitter);
  }

  private clearReconnectTimer(): void {
    if (this.reconnectTimer !== null) {
      clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }
  }

  private startPingTimer(): void {
    this.stopPingTimer();
    this.pingTimer = setInterval(() => {
      this.sendPing();
    }, PING_INTERVAL_MS);
  }

  private stopPingTimer(): void {
    if (this.pingTimer !== null) {
      clearInterval(this.pingTimer);
      this.pingTimer = null;
    }
  }

  private handleVisibilityChange = (): void => {
    if (document.visibilityState !== "visible" || this.disposed) return;
    if (!this.socket || this.socket.readyState !== WebSocket.OPEN) {
      this.forceReconnect();
      return;
    }
    this.sendPing();
  };

  private sendPing(): void {
    this.send({ type: "ping", t: Date.now() });
  }

  private send(msg: ClientMessage): boolean {
    if (!this.socket || this.socket.readyState !== WebSocket.OPEN) {
      return false;
    }
    this.socket.send(JSON.stringify(msg));
    return true;
  }

  private handleMessage(msg: ServerMessage): void {
    switch (msg.type) {
      case "snapshot":
        this.store.applySnapshot(msg);
        this.store.setConnectionState("live");
        if (this.token) {
          void this.sendAuthFrame(this.token).catch(() => {
            // Stale saved token handled in auth_error; stay spectator quietly.
          });
        }
        break;

      case "auth_ok":
        this.handleAuthOK(msg);
        break;

      case "auth_error":
        this.handleAuthError(msg);
        break;

      case "delta":
        this.store.applyDelta(msg);
        break;

      case "capture_ack":
        this.store.applyCaptureAck(msg);
        break;

      case "capture_rejected":
        this.store.applyCaptureRejected(msg);
        break;

      case "presence":
        this.store.setOnlineCount(msg.onlineCount);
        break;

      case "profile_updated":
        this.store.applyProfileUpdated(msg.user);
        break;

      case "resync_check":
        if (msg.currentSeq > this.store.contiguousSeq) {
          this.catchupTargetSeq = Math.max(this.catchupTargetSeq, msg.currentSeq);
          void this.catchUp(this.store.contiguousSeq);
        }
        break;

      case "pong":
        this.store.updateClockOffset(msg.serverTimeMs);
        break;

      case "error":
        this.store.setFeedback("error", msg.message || "Protocol error");
        break;
    }
  }

  private handleAuthOK(msg: AuthOKMessage): void {
    this.store.setSelf(msg.user);
    this.store.setAuthState("authenticated");
    if (this.authWaiter) {
      const waiter = this.authWaiter;
      this.authWaiter = null;
      clearTimeout(waiter.timer);
      waiter.resolve(msg.user);
    }
  }

  private handleAuthError(msg: AuthErrorMessage): void {
    // Clear stale/invalid token from localStorage and fall back quietly to spectator mode.
    if (msg.code === "UNAUTHENTICATED") {
      this.token = null;
      clearSavedToken();
    }
    this.store.setSelf(null);
    this.store.setAuthState("spectator");
    this.rejectAuthWaiter(new Error(msg.message || "Authentication failed"));
  }

  private rejectAuthWaiter(err: Error): void {
    if (!this.authWaiter) return;
    const waiter = this.authWaiter;
    this.authWaiter = null;
    clearTimeout(waiter.timer);
    waiter.reject(err);
  }

  private async ensureToken(): Promise<string> {
    if (this.token) return this.token;
    if (!this.sessionInFlight) {
      this.sessionInFlight = createSession()
        .then((res) => {
          this.token = res.token;
          saveToken(res.token);
          this.store.setSelf(res.user);
          return res.token;
        })
        .finally(() => {
          this.sessionInFlight = null;
        });
    }
    return this.sessionInFlight;
  }

  private sendAuthFrame(token: string): Promise<User> {
    if (this.authInFlight) return this.authInFlight;

    this.store.setAuthState("authenticating");
    const promise = new Promise<User>((resolve, reject) => {
      const timer = setTimeout(() => {
        if (this.authWaiter) {
          this.authWaiter = null;
          this.store.setAuthState("spectator");
          reject(new Error("Auth timed out"));
        }
      }, AUTH_TIMEOUT_MS);

      this.authWaiter = { resolve, reject, timer };
      if (!this.send({ type: "auth", token })) {
        this.rejectAuthWaiter(new Error("Not connected"));
      }
    }).finally(() => {
      this.authInFlight = null;
    });

    this.authInFlight = promise;
    return promise;
  }

  async ensureAuthenticated(): Promise<User> {
    if (this.store.authState === "authenticated" && this.store.self) {
      return this.store.self;
    }
    const token = await this.ensureToken();
    return this.sendAuthFrame(token);
  }

  async captureBlock(blockId: number): Promise<void> {
    const block = this.store.blocks[blockId];
    if (!block) return;

    if (this.store.connectionState !== "live") {
      this.store.setFeedback("warn", "Offline — wait for reconnect", blockId);
      return;
    }

    // Own-tile guard without burning cooldown or hitting the network.
    if (this.store.self && block.ownerId === this.store.self.id) {
      this.store.setFeedback("warn", "Already yours", blockId);
      return;
    }

    const nowServer = this.store.estimatedServerNowMs();
    if (this.store.cooldownUntilMs > nowServer) {
      const rem = Math.max(0.1, (this.store.cooldownUntilMs - nowServer) / 1000).toFixed(1);
      this.store.setFeedback("warn", `Cooling down · ${rem}s`, blockId);
      return;
    }

    const clientReqId = generateClientReqId();
    const pendingColor = this.store.self?.color ?? "#1F1E1A";
    this.store.addPendingBlock(blockId, clientReqId, pendingColor);

    try {
      const user = await this.ensureAuthenticated();
      // Re-check ownership & connection after async session creation/auth.
      const freshBlock = this.store.blocks[blockId];
      if (!freshBlock || this.store.connectionState !== "live") {
        this.store.clearPendingByReqId(blockId, clientReqId);
        return;
      }
      if (freshBlock.ownerId === user.id) {
        this.store.clearPendingByReqId(blockId, clientReqId);
        this.store.setFeedback("warn", "Already yours", blockId);
        return;
      }

      this.store.addPendingBlock(blockId, clientReqId, user.color);
      const sent = this.send({
        type: "capture",
        clientReqId,
        blockId,
        expectedVersion: freshBlock.version,
      });
      if (!sent) {
        this.store.clearPendingByReqId(blockId, clientReqId);
        this.store.setFeedback("warn", "Reconnecting — try again", blockId);
      }
    } catch {
      this.store.clearPendingByReqId(blockId, clientReqId);
      this.store.setFeedback("error", "Busy — try again", blockId);
    }
  }

  async renameSelf(displayName: string): Promise<User> {
    const token = await this.ensureToken();
    const res = await updateDisplayName(token, displayName);
    this.store.applyProfileUpdated(res.user);
    if (this.store.authState !== "authenticated" && this.socket?.readyState === WebSocket.OPEN) {
      void this.sendAuthFrame(token).catch(() => {
        // Non-fatal; REST rename succeeded.
      });
    }
    this.store.setFeedback("ok", `Renamed to ${res.user.displayName}`);
    return res.user;
  }

  private async catchUp(sinceSeq: number): Promise<void> {
    if (this.catchingUp || this.disposed) return;
    this.catchingUp = true;

    try {
      let cursor = sinceSeq;
      while (!this.disposed) {
        const res = await fetchEventsSince(cursor);
        if (this.disposed) return;

        if (res.resyncRequired) {
          this.forceReconnect();
          return;
        }

        this.store.updateClockOffset(res.serverTimeMs);
        for (const ev of res.events) {
          this.store.applyDelta(ev, { fromCatchup: true });
        }

        if (this.catchupTargetSeq > this.store.contiguousSeq && res.currentSeq > cursor) {
          cursor = this.store.contiguousSeq;
          continue;
        }
        break;
      }
    } catch {
      // Transient fetch failure; next resync_check or reconnect will recover.
    } finally {
      this.catchingUp = false;
      this.catchupTargetSeq = -1;
    }
  }
}

function generateClientReqId(): string {
  if (typeof crypto !== "undefined" && typeof crypto.randomUUID === "function") {
    return crypto.randomUUID();
  }
  return `req-${Date.now()}-${Math.random().toString(16).slice(2, 10)}`;
}

function loadSavedToken(): string | null {
  try {
    return localStorage.getItem(TOKEN_STORAGE_KEY);
  } catch {
    return null;
  }
}

function saveToken(token: string): void {
  try {
    localStorage.setItem(TOKEN_STORAGE_KEY, token);
  } catch {
    // Ignore storage quota/privacy mode failures.
  }
}

function clearSavedToken(): void {
  try {
    localStorage.removeItem(TOKEN_STORAGE_KEY);
  } catch {
    // Ignore storage errors.
  }
}
