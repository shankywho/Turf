import {
  BOARD_HEIGHT,
  BOARD_WIDTH,
  DEFAULT_COOLDOWN_MS,
  DEFAULT_SHIELD_MS,
  TOTAL_BLOCKS,
  type CaptureAckMessage,
  type CaptureRejectedMessage,
  type DeltaMessage,
  type Rules,
  type SnapshotMessage,
  type User,
} from "../types/protocol";

export type ConnectionState = "connecting" | "live" | "reconnecting" | "offline";
export type AuthState = "spectator" | "authenticating" | "authenticated";

export interface BlockState {
  id: number;
  x: number;
  y: number;
  ownerId: string | null;
  version: number;
  lockedUntilMs: number;
}

export interface PendingBlock {
  clientReqId: string;
  startedAtMs: number;
  color: string;
}

export interface ActivityEntry {
  id: string;
  actorName: string;
  actorColor: string;
  prevOwnerName: string | null;
  blockId: number;
  atMs: number;
}

export interface FeedbackMessage {
  id: number;
  kind: "ok" | "warn" | "error";
  text: string;
  blockId: number | null;
  atMs: number;
}

export interface LeaderboardEntry {
  user: User;
  count: number;
  isSelf: boolean;
}

export interface RippleEffect {
  blockId: number;
  color: string;
  startedAtMs: number;
  durationMs: number;
}

export interface PopEffect {
  blockId: number;
  startedAtMs: number;
  durationMs: number;
}

export interface ShakeEffect {
  blockId: number;
  startedAtMs: number;
  durationMs: number;
}

export interface BoardStoreSnapshot {
  version: number;
  connectionState: ConnectionState;
  authState: AuthState;
  self: User | null;
  onlineCount: number;
  claimedCount: number;
  totalBlocks: number;
  contiguousSeq: number;
  rules: Rules;
  hoveredBlockId: number | null;
  focusedBlockId: number | null;
  cooldownUntilMs: number;
  lastActivity: ActivityEntry | null;
  lastFeedback: FeedbackMessage | null;
}

export type GapHandler = (sinceSeq: number) => void;
export type Listener = () => void;

const GAP_TIMER_MS = 150;
const RIPPLE_DURATION_MS = 650;
const POP_DURATION_MS = 180;
const SHAKE_DURATION_MS = 260;

export class BoardStore {
  blocks: BlockState[];
  users = new Map<string, User>();
  self: User | null = null;
  rules: Rules = {
    width: BOARD_WIDTH,
    height: BOARD_HEIGHT,
    shieldMs: DEFAULT_SHIELD_MS,
    cooldownMs: DEFAULT_COOLDOWN_MS,
  };
  onlineCount = 0;
  claimedCount = 0;
  contiguousSeq = 0;
  seenSeqs = new Set<number>();
  clockOffsetMs = 0;
  connectionState: ConnectionState = "connecting";
  authState: AuthState = "spectator";
  cooldownUntilMs = 0;
  hoveredBlockId: number | null = null;
  focusedBlockId: number | null = null;
  pendingBlocks = new Map<number, PendingBlock>();
  lastActivity: ActivityEntry | null = null;
  lastFeedback: FeedbackMessage | null = null;

  ripples: RippleEffect[] = [];
  pops: PopEffect[] = [];
  shakes: ShakeEffect[] = [];

  private version = 0;
  private feedbackSeq = 0;
  private activitySeq = 0;
  private listeners = new Set<Listener>();
  private renderListeners = new Set<Listener>();
  private cachedSnapshot: BoardStoreSnapshot | null = null;
  private gapTimer: ReturnType<typeof setTimeout> | null = null;
  private onGap: GapHandler | null = null;
  private nowFn: () => number;

  constructor(nowFn: () => number = () => Date.now()) {
    this.nowFn = nowFn;
    this.blocks = createEmptyBlocks();
  }

  setGapHandler(handler: GapHandler | null): void {
    this.onGap = handler;
  }

  subscribe = (listener: Listener): (() => void) => {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  };

  /**
   * Lightweight listener invoked whenever canvas needs a redraw (including animations,
   * hover changes, or board updates) without forcing React re-renders.
   */
  subscribeRender = (listener: Listener): (() => void) => {
    this.renderListeners.add(listener);
    return () => {
      this.renderListeners.delete(listener);
    };
  };

  getSnapshot = (): BoardStoreSnapshot => {
    if (!this.cachedSnapshot) {
      this.cachedSnapshot = {
        version: this.version,
        connectionState: this.connectionState,
        authState: this.authState,
        self: this.self,
        onlineCount: this.onlineCount,
        claimedCount: this.claimedCount,
        totalBlocks: TOTAL_BLOCKS,
        contiguousSeq: this.contiguousSeq,
        rules: this.rules,
        hoveredBlockId: this.hoveredBlockId,
        focusedBlockId: this.focusedBlockId,
        cooldownUntilMs: this.cooldownUntilMs,
        lastActivity: this.lastActivity,
        lastFeedback: this.lastFeedback,
      };
    }
    return this.cachedSnapshot;
  };

  estimatedServerNowMs(): number {
    return this.nowFn() + this.clockOffsetMs;
  }

  updateClockOffset(serverTimeMs: number): void {
    if (typeof serverTimeMs === "number" && serverTimeMs > 0) {
      this.clockOffsetMs = serverTimeMs - this.nowFn();
    }
  }

  setConnectionState(state: ConnectionState): void {
    if (this.connectionState === state) return;
    this.connectionState = state;
    if (state !== "live") {
      // Clear pending optimistic rings on disconnect — never auto-replay stale clicks.
      this.pendingBlocks.clear();
      this.clearGapTimer();
    }
    this.emit(true);
  }

  setAuthState(state: AuthState): void {
    if (this.authState === state) return;
    this.authState = state;
    this.emit(false);
  }

  setSelf(user: User | null): void {
    this.self = user;
    if (user) {
      this.users.set(user.id, user);
    }
    this.emit(true);
  }

  setOnlineCount(count: number): void {
    if (this.onlineCount === count) return;
    this.onlineCount = Math.max(0, count);
    this.emit(false);
  }

  setHoveredBlock(blockId: number | null): void {
    if (this.hoveredBlockId === blockId) return;
    this.hoveredBlockId = blockId;
    this.emit(true);
  }

  setFocusedBlock(blockId: number | null): void {
    if (this.focusedBlockId === blockId) return;
    this.focusedBlockId = blockId;
    this.emit(true);
  }

  setFeedback(kind: FeedbackMessage["kind"], text: string, blockId: number | null = null): void {
    this.feedbackSeq += 1;
    this.lastFeedback = {
      id: this.feedbackSeq,
      kind,
      text,
      blockId,
      atMs: this.nowFn(),
    };
    this.emit(false);
  }

  addPendingBlock(blockId: number, clientReqId: string, color: string): void {
    this.pendingBlocks.set(blockId, {
      clientReqId,
      startedAtMs: this.nowFn(),
      color,
    });
    this.emitRender();
  }

  clearPendingByReqId(blockId: number, clientReqId: string): void {
    const p = this.pendingBlocks.get(blockId);
    if (p && p.clientReqId === clientReqId) {
      this.pendingBlocks.delete(blockId);
      this.emitRender();
    }
  }

  clearAllPending(): void {
    if (this.pendingBlocks.size === 0) return;
    this.pendingBlocks.clear();
    this.emitRender();
  }

  applySnapshot(msg: SnapshotMessage): void {
    this.clearGapTimer();
    this.pendingBlocks.clear();
    this.seenSeqs.clear();
    this.ripples = [];
    this.pops = [];
    this.shakes = [];

    this.rules = msg.rules || this.rules;
    this.updateClockOffset(msg.serverTimeMs);
    this.contiguousSeq = msg.seq;
    this.onlineCount = msg.onlineCount;

    if (msg.self) {
      this.self = msg.self;
      this.authState = "authenticated";
    }

    this.users.clear();
    for (const u of msg.users) {
      this.users.set(u.id, u);
    }
    if (this.self) {
      this.users.set(this.self.id, this.self);
    }

    const nextBlocks = createEmptyBlocks();
    let claimed = 0;
    for (const tuple of msg.blocks) {
      const [id, ownerIdx, version, lockedUntilMs] = tuple;
      if (id < 0 || id >= TOTAL_BLOCKS) continue;
      const owner = ownerIdx >= 0 && ownerIdx < msg.users.length ? msg.users[ownerIdx] : null;
      const ownerId = owner ? owner.id : null;
      if (ownerId) claimed += 1;
      nextBlocks[id] = {
        id,
        x: id % BOARD_WIDTH,
        y: Math.floor(id / BOARD_WIDTH),
        ownerId,
        version,
        lockedUntilMs: lockedUntilMs || 0,
      };
    }

    this.blocks = nextBlocks;
    this.claimedCount = claimed;
    this.emit(true);
  }

  /**
   * Applies a delta using two separate ordering tracks:
   * 1) Visual tile state updates immediately whenever incoming.version > local.version.
   * 2) Sequence tracking advances contiguousSeq only in order, scheduling a ~150ms gap
   *    timer when a future seq arrives before its predecessor.
   */
  applyDelta(delta: DeltaMessage, opts?: { fromCatchup?: boolean }): boolean {
    const block = this.blocks[delta.blockId];
    if (!block) return false;

    const prevOwner = block.ownerId ? this.users.get(block.ownerId) ?? null : null;
    this.users.set(delta.owner.id, delta.owner);

    let tileUpdated = false;
    if (delta.version > block.version) {
      const wasClaimed = block.ownerId !== null;
      block.ownerId = delta.owner.id;
      block.version = delta.version;
      block.lockedUntilMs = delta.lockedUntilMs || 0;
      if (!wasClaimed) {
        this.claimedCount += 1;
      }
      tileUpdated = true;

      // Drop pending ring if this delta resolved our block
      this.pendingBlocks.delete(delta.blockId);

      // Visual feedback (suppress ripple storm during historical catch-up replay)
      if (!opts?.fromCatchup) {
        const now = this.nowFn();
        this.pops.push({
          blockId: delta.blockId,
          startedAtMs: now,
          durationMs: POP_DURATION_MS,
        });
        if (!this.self || delta.owner.id !== this.self.id) {
          this.ripples.push({
            blockId: delta.blockId,
            color: delta.owner.color,
            startedAtMs: now,
            durationMs: RIPPLE_DURATION_MS,
          });
        }
        const prevName = delta.prevOwnerId
          ? this.users.get(delta.prevOwnerId)?.displayName ?? prevOwner?.displayName ?? null
          : null;
        this.activitySeq += 1;
        this.lastActivity = {
          id: `${this.activitySeq}-${delta.seq}`,
          actorName: delta.owner.displayName,
          actorColor: delta.owner.color,
          prevOwnerName: prevName,
          blockId: delta.blockId,
          atMs: now,
        };
      }
    }

    // Track sequence contiguity independently of tile version updates.
    if (delta.seq > this.contiguousSeq) {
      this.seenSeqs.add(delta.seq);
      while (this.seenSeqs.has(this.contiguousSeq + 1)) {
        this.seenSeqs.delete(this.contiguousSeq + 1);
        this.contiguousSeq += 1;
      }
      if (this.seenSeqs.size > 0) {
        this.scheduleGapTimer();
      } else {
        this.clearGapTimer();
      }
    }

    if (tileUpdated) {
      this.emit(true);
    }
    return tileUpdated;
  }

  applyCaptureAck(msg: CaptureAckMessage): void {
    this.updateClockOffset(msg.serverTimeMs);
    this.clearPendingByReqId(msg.blockId, msg.clientReqId);
    this.cooldownUntilMs = msg.serverTimeMs + msg.cooldownMs;

    const block = this.blocks[msg.blockId];
    if (block && this.self && msg.version > block.version) {
      const wasClaimed = block.ownerId !== null;
      block.ownerId = this.self.id;
      block.version = msg.version;
      block.lockedUntilMs = msg.lockedUntilMs;
      if (!wasClaimed) {
        this.claimedCount += 1;
      }
      this.pops.push({
        blockId: msg.blockId,
        startedAtMs: this.nowFn(),
        durationMs: POP_DURATION_MS,
      });
    }

    this.setFeedback("ok", `Claimed #${msg.blockId}`, msg.blockId);
    this.emitRender();
  }

  applyCaptureRejected(msg: CaptureRejectedMessage): void {
    this.updateClockOffset(msg.serverTimeMs);
    this.clearPendingByReqId(msg.blockId, msg.clientReqId);

    const block = this.blocks[msg.blockId];
    if (block && msg.current && msg.current.version >= block.version) {
      const wasClaimed = block.ownerId !== null;
      if (msg.current.owner) {
        this.users.set(msg.current.owner.id, msg.current.owner);
        block.ownerId = msg.current.owner.id;
        if (!wasClaimed) this.claimedCount += 1;
      } else {
        block.ownerId = null;
        if (wasClaimed) this.claimedCount = Math.max(0, this.claimedCount - 1);
      }
      block.version = msg.current.version;
      block.lockedUntilMs = msg.current.lockedUntilMs ?? 0;
    }

    if (msg.reason === "COOLDOWN" && msg.retryAfterMs > 0) {
      this.cooldownUntilMs = msg.serverTimeMs + msg.retryAfterMs;
    }

    this.shakes.push({
      blockId: msg.blockId,
      startedAtMs: this.nowFn(),
      durationMs: SHAKE_DURATION_MS,
    });

    const label = formatRejectionMessage(msg);
    const kind = msg.reason === "ALREADY_OWNED" ? "warn" : "error";
    this.setFeedback(kind, label, msg.blockId);
    this.emitRender();
  }

  applyProfileUpdated(user: User): void {
    this.users.set(user.id, user);
    if (this.self && this.self.id === user.id) {
      this.self = user;
    }
    this.emit(true);
  }

  computeLeaderboard(limit = 5): LeaderboardEntry[] {
    const counts = new Map<string, number>();
    for (let i = 0; i < this.blocks.length; i++) {
      const ownerId = this.blocks[i].ownerId;
      if (ownerId) {
        counts.set(ownerId, (counts.get(ownerId) ?? 0) + 1);
      }
    }

    const entries: LeaderboardEntry[] = [];
    for (const [id, count] of counts) {
      const user = this.users.get(id);
      if (!user) continue;
      entries.push({
        user,
        count,
        isSelf: this.self?.id === id,
      });
    }

    entries.sort((a, b) => {
      if (b.count !== a.count) return b.count - a.count;
      const nameCmp = a.user.displayName.localeCompare(b.user.displayName);
      if (nameCmp !== 0) return nameCmp;
      return a.user.id.localeCompare(b.user.id);
    });

    return entries.slice(0, limit);
  }

  pruneExpiredEffects(nowMs: number): boolean {
    this.ripples = this.ripples.filter((r) => nowMs - r.startedAtMs < r.durationMs);
    this.pops = this.pops.filter((p) => nowMs - p.startedAtMs < p.durationMs);
    this.shakes = this.shakes.filter((s) => nowMs - s.startedAtMs < s.durationMs);
    return this.ripples.length > 0 || this.pops.length > 0 || this.shakes.length > 0;
  }

  hasActiveShields(): boolean {
    const serverNow = this.estimatedServerNowMs();
    for (let i = 0; i < this.blocks.length; i++) {
      if (this.blocks[i].lockedUntilMs > serverNow) {
        return true;
      }
    }
    return false;
  }

  hasActiveVisualWork(nowMs: number): boolean {
    if (this.pendingBlocks.size > 0) return true;
    if (this.pruneExpiredEffects(nowMs)) return true;
    return this.hasActiveShields();
  }

  dispose(): void {
    this.clearGapTimer();
    this.listeners.clear();
    this.renderListeners.clear();
  }

  private scheduleGapTimer(): void {
    if (this.gapTimer !== null) return;
    this.gapTimer = setTimeout(() => {
      this.gapTimer = null;
      if (this.seenSeqs.size > 0 && this.onGap) {
        this.onGap(this.contiguousSeq);
      }
    }, GAP_TIMER_MS);
  }

  private clearGapTimer(): void {
    if (this.gapTimer !== null) {
      clearTimeout(this.gapTimer);
      this.gapTimer = null;
    }
  }

  private emit(redrawCanvas: boolean): void {
    this.version += 1;
    this.cachedSnapshot = null;
    for (const listener of this.listeners) {
      listener();
    }
    if (redrawCanvas) {
      this.emitRender();
    }
  }

  private emitRender(): void {
    for (const listener of this.renderListeners) {
      listener();
    }
  }
}

export function createEmptyBlocks(): BlockState[] {
  const arr = new Array<BlockState>(TOTAL_BLOCKS);
  for (let i = 0; i < TOTAL_BLOCKS; i++) {
    arr[i] = {
      id: i,
      x: i % BOARD_WIDTH,
      y: Math.floor(i / BOARD_WIDTH),
      ownerId: null,
      version: 0,
      lockedUntilMs: 0,
    };
  }
  return arr;
}

export function formatRejectionMessage(msg: CaptureRejectedMessage): string {
  switch (msg.reason) {
    case "LOCKED_BY_OTHER": {
      const secs = Math.max(0.1, msg.retryAfterMs / 1000).toFixed(1);
      return `Locked · ${secs}s`;
    }
    case "ALREADY_OWNED":
      return "Already yours";
    case "STALE_VERSION": {
      const ownerName = msg.current?.owner?.displayName;
      return ownerName ? `Just claimed by ${ownerName}` : "Updated — try again";
    }
    case "COOLDOWN": {
      const secs = Math.max(0.1, msg.retryAfterMs / 1000).toFixed(1);
      return `Cooling down · ${secs}s`;
    }
    case "IN_FLIGHT":
      return "Claim in progress";
    case "UNAUTHENTICATED":
      return "Sign-in required";
    case "SERVER_BUSY":
      return "Busy — try again";
    case "INVALID_REQUEST":
      return "Invalid tile request";
    default:
      return "Could not claim tile";
  }
}
