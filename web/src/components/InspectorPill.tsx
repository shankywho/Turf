import { useEffect, useState } from "react";
import type { BoardStore, FeedbackMessage } from "../state/boardStore";

interface InspectorPillProps {
  store: BoardStore;
  blockId: number | null;
  cooldownUntilMs: number;
  feedback: FeedbackMessage | null;
}

export function InspectorPill({
  store,
  blockId,
  cooldownUntilMs,
  feedback,
}: InspectorPillProps) {
  const [, setTick] = useState(0);

  const block = blockId !== null ? store.blocks[blockId] ?? null : null;
  const owner = block?.ownerId ? store.users.get(block.ownerId) ?? null : null;
  const serverNow = store.estimatedServerNowMs();
  const shieldRemMs = block ? Math.max(0, block.lockedUntilMs - serverNow) : 0;
  const cooldownRemMs = Math.max(0, cooldownUntilMs - serverNow);
  const showFeedback = feedback !== null && Date.now() - feedback.atMs < 2400;

  useEffect(() => {
    if (shieldRemMs <= 0 && cooldownRemMs <= 0 && !showFeedback) return;
    const id = setInterval(() => setTick((t) => t + 1), 100);
    return () => clearInterval(id);
  }, [shieldRemMs, cooldownRemMs, showFeedback]);

  if (!block && !showFeedback && cooldownRemMs <= 0) {
    return (
      <div className="hud-pill inspector-pill inspector-hint" aria-hidden="true">
        Click any tile to capture · Drag to pan · Scroll to zoom
      </div>
    );
  }

  const cooldownDuration = store.rules.cooldownMs || 600;
  const cooldownProgress = Math.min(1, cooldownRemMs / cooldownDuration);
  const ringCircumference = 2 * Math.PI * 6;

  return (
    <div className="hud-pill inspector-pill">
      {block && (
        <>
          <span className="tabular-stat inspector-coord">
            #{block.id} · ({block.x}, {block.y})
          </span>
          <span className="hud-divider" aria-hidden="true" />
          <span className="inspector-owner">
            <span
              className="swatch"
              style={{ backgroundColor: owner?.color ?? "#EAE7DF" }}
              aria-hidden="true"
            />
            <span>{owner ? owner.displayName : "Unclaimed"}</span>
          </span>
          {shieldRemMs > 0 && (
            <>
              <span className="hud-divider" aria-hidden="true" />
              <span className="tabular-stat inspector-shield">
                Locked · {(shieldRemMs / 1000).toFixed(1)}s
              </span>
            </>
          )}
        </>
      )}

      {showFeedback && feedback && (
        <>
          {block && <span className="hud-divider" aria-hidden="true" />}
          <span className="inspector-feedback" data-kind={feedback.kind}>
            {feedback.text}
          </span>
        </>
      )}

      {cooldownRemMs > 0 && (
        <svg
          className="cooldown-ring"
          width="16"
          height="16"
          viewBox="0 0 16 16"
          aria-label="Cooldown active"
        >
          <circle cx="8" cy="8" r="6" fill="none" stroke="#E2E0D8" strokeWidth="2" />
          <circle
            cx="8"
            cy="8"
            r="6"
            fill="none"
            stroke="#1F1E1A"
            strokeWidth="2"
            strokeDasharray={ringCircumference}
            strokeDashoffset={ringCircumference * (1 - cooldownProgress)}
            transform="rotate(-90 8 8)"
          />
        </svg>
      )}
    </div>
  );
}
