import type { ConnectionState } from "../state/boardStore";

interface ReconnectBannerProps {
  connectionState: ConnectionState;
}

export function ReconnectBanner({ connectionState }: ReconnectBannerProps) {
  if (connectionState !== "reconnecting" && connectionState !== "offline") {
    return null;
  }

  return (
    <div className="hud-pill reconnect-banner" role="status" aria-live="polite">
      <span className="status-dot" data-state={connectionState} aria-hidden="true" />
      <span>
        {connectionState === "reconnecting"
          ? "Reconnecting… syncing missed moves"
          : "Offline — waiting for backend"}
      </span>
    </div>
  );
}
