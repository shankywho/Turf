import { afterEach, describe, expect, it, vi } from "vitest";
import { BoardStore } from "./boardStore";
import type { DeltaMessage, SnapshotMessage, User } from "../types/protocol";

const alice: User = { id: "u-alice", displayName: "Alice", color: "#C94A38" };
const bob: User = { id: "u-bob", displayName: "Bob", color: "#2D6A7B" };

function makeSnapshot(seq = 9, serverTimeMs = 10_000): SnapshotMessage {
  return {
    type: "snapshot",
    seq,
    serverTimeMs,
    self: null,
    rules: { width: 40, height: 25, shieldMs: 5000, cooldownMs: 600 },
    users: [alice, bob],
    blocks: [
      [0, 0, 2, 15_000],
      [1, 1, 1, 0],
      [2, -1, 0, 0],
    ],
    onlineCount: 2,
  };
}

function makeDelta(seq: number, blockId: number, version: number, owner: User): DeltaMessage {
  return {
    type: "delta",
    seq,
    blockId,
    owner,
    prevOwnerId: null,
    version,
    lockedUntilMs: 16_000,
    atMs: 11_000,
  };
}

describe("BoardStore", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  it("populates blocks, claimedCount, users, contiguousSeq, and clockOffsetMs from snapshot", () => {
    const store = new BoardStore(() => 9_500);
    store.applySnapshot(makeSnapshot(9, 10_000));

    expect(store.blocks).toHaveLength(1000);
    expect(store.claimedCount).toBe(2);
    expect(store.users.size).toBe(2);
    expect(store.contiguousSeq).toBe(9);
    expect(store.clockOffsetMs).toBe(500);
    expect(store.blocks[0]).toMatchObject({ id: 0, ownerId: "u-alice", version: 2, lockedUntilMs: 15_000 });
    expect(store.blocks[2]).toMatchObject({ id: 2, ownerId: null, version: 0, lockedUntilMs: 0 });
  });

  it("applies out-of-order delta immediately while holding contiguousSeq until gap fills", () => {
    vi.useFakeTimers();
    const onGap = vi.fn();
    const store = new BoardStore(() => 10_000);
    store.setGapHandler(onGap);
    store.applySnapshot(makeSnapshot(9, 10_000));

    // seq=11 arrives before seq=10
    store.applyDelta(makeDelta(11, 5, 1, alice));
    expect(store.blocks[5].ownerId).toBe("u-alice");
    expect(store.contiguousSeq).toBe(9);
    expect(onGap).not.toHaveBeenCalled();

    // seq=10 arrives before 150ms -> advances contiguousSeq to 11 and cancels timer
    store.applyDelta(makeDelta(10, 4, 1, bob));
    expect(store.contiguousSeq).toBe(11);
    vi.advanceTimersByTime(200);
    expect(onGap).not.toHaveBeenCalled();
  });

  it("triggers gap handler after ~150ms when missing seq stays unresolved", () => {
    vi.useFakeTimers();
    const onGap = vi.fn();
    const store = new BoardStore(() => 10_000);
    store.setGapHandler(onGap);
    store.applySnapshot(makeSnapshot(9, 10_000));

    store.applyDelta(makeDelta(12, 6, 1, alice));
    expect(store.contiguousSeq).toBe(9);
    vi.advanceTimersByTime(140);
    expect(onGap).not.toHaveBeenCalled();
    vi.advanceTimersByTime(20);
    expect(onGap).toHaveBeenCalledWith(9);
  });

  it("never lets a stale version overwrite a newer local block state", () => {
    const store = new BoardStore(() => 10_000);
    store.applySnapshot(makeSnapshot(9, 10_000));

    const updated = store.applyDelta(makeDelta(10, 0, 1, bob));
    expect(updated).toBe(false);
    expect(store.blocks[0].ownerId).toBe("u-alice");
    expect(store.blocks[0].version).toBe(2);
  });

  it("reconciles current state and removes pending ring on capture_rejected", () => {
    const store = new BoardStore(() => 10_000);
    store.applySnapshot(makeSnapshot(9, 10_000));
    store.addPendingBlock(2, "req-1", alice.color);

    store.applyCaptureRejected({
      type: "capture_rejected",
      clientReqId: "req-1",
      blockId: 2,
      reason: "LOCKED_BY_OTHER",
      current: { owner: bob, version: 1, lockedUntilMs: 14_000 },
      retryAfterMs: 3200,
      serverTimeMs: 10_800,
    });

    expect(store.pendingBlocks.size).toBe(0);
    expect(store.blocks[2].ownerId).toBe("u-bob");
    expect(store.blocks[2].version).toBe(1);
    expect(store.blocks[2].lockedUntilMs).toBe(14_000);
    expect(store.lastFeedback?.text).toBe("Locked · 3.2s");
  });

  it("clears pending rings on disconnect without wiping board state", () => {
    const store = new BoardStore(() => 10_000);
    store.applySnapshot(makeSnapshot(9, 10_000));
    store.setConnectionState("live");
    store.addPendingBlock(2, "req-1", alice.color);

    store.setConnectionState("reconnecting");
    expect(store.pendingBlocks.size).toBe(0);
    expect(store.claimedCount).toBe(2);
  });

  it("computes leaderboard ordered by count then displayName deterministically", () => {
    const store = new BoardStore(() => 10_000);
    store.applySnapshot(makeSnapshot(9, 10_000));
    // Give Alice and Bob equal counts (1 each) -> Alice sorts first alphabetically.
    let lb = store.computeLeaderboard(5);
    expect(lb.map((e) => e.user.id)).toEqual(["u-alice", "u-bob"]);

    // Give Bob 2 more blocks -> Bob leads 3 to 1.
    store.applyDelta(makeDelta(10, 10, 1, bob));
    store.applyDelta(makeDelta(11, 11, 1, bob));
    lb = store.computeLeaderboard(5);
    expect(lb[0]).toMatchObject({ user: bob, count: 3 });
    expect(lb[1]).toMatchObject({ user: alice, count: 1 });
  });
});
