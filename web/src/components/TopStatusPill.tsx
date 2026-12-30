import type { ConnectionState } from "../state/boardStore";

interface TopStatusPillProps {
  connectionState: ConnectionState;
  onlineCount: number;
  claimedCount: number;
  totalBlocks: number;
}

const STATE_LABEL: Record<ConnectionState, string> = {
  connecting: "Connecting",
  live: "Live",
  reconnecting: "Reconnecting",
  offline: "Offline",
};

export function TopStatusPill({
  connectionState,
  onlineCount,
  claimedCount,
  totalBlocks,
}: TopStatusPillProps) {
  return (
    <header className="hud-pill top-status-pill" aria-label="Turf board status">
      <span className="wordmark">Turf</span>
      <span className="hud-divider" aria-hidden="true" />
      <span className="status-inline">
        <span className="status-dot" data-state={connectionState} aria-hidden="true" />
        <span>{STATE_LABEL[connectionState]}</span>
      </span>
      <span className="hud-divider" aria-hidden="true" />
      <span className="tabular-stat" title="Online players and spectators">
        {onlineCount} online
      </span>
      <span className="hud-divider top-claimed-sep" aria-hidden="true" />
      <span className="tabular-stat top-claimed-stat" title="Claimed blocks">
        {claimedCount.toLocaleString()} / {totalBlocks.toLocaleString()}
      </span>
    </header>
  );
}
