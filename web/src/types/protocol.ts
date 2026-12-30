export const BOARD_WIDTH = 40;
export const BOARD_HEIGHT = 25;
export const TOTAL_BLOCKS = 1000;
export const DEFAULT_SHIELD_MS = 5000;
export const DEFAULT_COOLDOWN_MS = 600;

export type RejectionReason =
  | "UNAUTHENTICATED"
  | "INVALID_REQUEST"
  | "COOLDOWN"
  | "IN_FLIGHT"
  | "ALREADY_OWNED"
  | "LOCKED_BY_OTHER"
  | "STALE_VERSION"
  | "NOT_FOUND"
  | "CONFLICT"
  | "SERVER_BUSY";

export interface User {
  id: string;
  displayName: string;
  color: string;
}

export interface Rules {
  width: number;
  height: number;
  shieldMs: number;
  cooldownMs: number;
}

export interface BlockStateDTO {
  owner: User | null;
  version: number;
  lockedUntilMs: number | null;
}

/**
 * Compact 4-element tuple sent by backend snapshot:
 * [id, ownerIdx, version, lockedUntilMs]
 * ownerIdx === -1 means unclaimed; lockedUntilMs === 0 means unlocked/unclaimed.
 */
export type BlockTuple = [
  id: number,
  ownerIdx: number,
  version: number,
  lockedUntilMs: number,
];

// Client -> Server frames
export interface AuthRequest {
  type: "auth";
  token: string;
}

export interface CaptureRequest {
  type: "capture";
  clientReqId: string;
  blockId: number;
  expectedVersion: number;
}

export interface PingRequest {
  type: "ping";
  t: number;
}

export type ClientMessage = AuthRequest | CaptureRequest | PingRequest;

// Server -> Client frames
export interface SnapshotMessage {
  type: "snapshot";
  seq: number;
  serverTimeMs: number;
  self: User | null;
  rules: Rules;
  users: User[];
  blocks: BlockTuple[];
  onlineCount: number;
}

export interface AuthOKMessage {
  type: "auth_ok";
  user: User;
  cooldownMs: number;
}

export interface AuthErrorMessage {
  type: "auth_error";
  code: string;
  message: string;
}

export interface DeltaMessage {
  type: "delta";
  seq: number;
  blockId: number;
  owner: User;
  prevOwnerId: string | null;
  version: number;
  lockedUntilMs: number;
  atMs: number;
}

export interface CaptureAckMessage {
  type: "capture_ack";
  clientReqId: string;
  seq: number;
  blockId: number;
  version: number;
  lockedUntilMs: number;
  cooldownMs: number;
  serverTimeMs: number;
}

export interface CaptureRejectedMessage {
  type: "capture_rejected";
  clientReqId: string;
  blockId: number;
  reason: RejectionReason | string;
  current: BlockStateDTO | null;
  retryAfterMs: number;
  serverTimeMs: number;
}

export interface PresenceMessage {
  type: "presence";
  onlineCount: number;
}

export interface ProfileUpdatedMessage {
  type: "profile_updated";
  user: User;
}

export interface ResyncCheckMessage {
  type: "resync_check";
  currentSeq: number;
}

export interface PongMessage {
  type: "pong";
  t: number;
  serverTimeMs: number;
}

export interface ErrorMessage {
  type: "error";
  code: string;
  message: string;
}

export type ServerMessage =
  | SnapshotMessage
  | AuthOKMessage
  | AuthErrorMessage
  | DeltaMessage
  | CaptureAckMessage
  | CaptureRejectedMessage
  | PresenceMessage
  | ProfileUpdatedMessage
  | ResyncCheckMessage
  | PongMessage
  | ErrorMessage;

// REST responses
export interface SessionResponse {
  user: User;
  token: string;
}

export interface MeResponse {
  user: User;
}

export interface EventsResponse {
  resyncRequired: false;
  currentSeq: number;
  serverTimeMs: number;
  events: DeltaMessage[];
}

export interface ResyncRequiredResponse {
  resyncRequired: true;
  currentSeq: number;
}

export type FetchEventsResult = EventsResponse | ResyncRequiredResponse;
