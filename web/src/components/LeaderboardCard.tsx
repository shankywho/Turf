import { useState } from "react";
import type { LeaderboardEntry } from "../state/boardStore";
import type { User } from "../types/protocol";

interface LeaderboardCardProps {
  entries: LeaderboardEntry[];
  claimedCount: number;
  self: User | null;
  onRename: (displayName: string) => Promise<User>;
}

export function LeaderboardCard({
  entries,
  claimedCount,
  self,
  onRename,
}: LeaderboardCardProps) {
  const [collapsed, setCollapsed] = useState(() =>
    typeof window !== "undefined" ? window.innerWidth < 640 : false,
  );
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState("");
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const maxCount = entries.length > 0 ? Math.max(1, entries[0].count) : 1;

  const beginEdit = () => {
    setDraft(self?.displayName ?? "");
    setError(null);
    setEditing(true);
  };

  const cancelEdit = () => {
    setEditing(false);
    setError(null);
  };

  const submitEdit = async (e: React.FormEvent) => {
    e.preventDefault();
    const trimmed = draft.trim().replace(/\s+/g, " ");
    const len = Array.from(trimmed).length;
    if (len === 0) {
      setError("Name cannot be blank");
      return;
    }
    if (len > 20) {
      setError("Max 20 characters");
      return;
    }

    setSaving(true);
    setError(null);
    try {
      await onRename(trimmed);
      setEditing(false);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Could not save name");
    } finally {
      setSaving(false);
    }
  };

  if (collapsed) {
    return (
      <button
        type="button"
        className="hud-pill leaderboard-chip"
        onClick={() => setCollapsed(false)}
        aria-expanded={false}
      >
        {self && (
          <span
            className="swatch"
            style={{ backgroundColor: self.color }}
            aria-hidden="true"
          />
        )}
        <span>Board</span>
      </button>
    );
  }

  return (
    <aside className="hud-pill leaderboard-card" aria-label="Leaderboard and player profile">
      <div className="lb-header">
        <span className="lb-title">Leaders</span>
        <button
          type="button"
          className="lb-collapse-btn"
          onClick={() => setCollapsed(true)}
          aria-label="Collapse leaderboard"
        >
          Hide
        </button>
      </div>

      {claimedCount === 0 ? (
        <p className="lb-empty">
          Click any tile to claim. Open a second tab to race.
        </p>
      ) : (
        <ol className="lb-list">
          {entries.map((entry) => (
            <li
              key={entry.user.id}
              className="lb-row"
              data-self={entry.isSelf ? "true" : undefined}
            >
              <span
                className="lb-bar"
                style={{
                  width: `${Math.max(4, Math.round((entry.count / maxCount) * 100))}%`,
                  backgroundColor: entry.user.color,
                }}
                aria-hidden="true"
              />
              <span className="lb-name-wrap">
                <span
                  className="swatch"
                  style={{ backgroundColor: entry.user.color }}
                  aria-hidden="true"
                />
                <span className="lb-name">{entry.user.displayName}</span>
                {entry.isSelf && <span className="lb-you">you</span>}
              </span>
              <span className="lb-count tabular-stat">{entry.count}</span>
            </li>
          ))}
        </ol>
      )}

      <div className="lb-profile">
        {editing ? (
          <form className="rename-form" onSubmit={submitEdit}>
            <input
              type="text"
              className="rename-input"
              value={draft}
              onChange={(e) => setDraft(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Escape") cancelEdit();
              }}
              placeholder="Display name"
              maxLength={24}
              autoFocus
              disabled={saving}
              aria-label="Display name"
            />
            <div className="rename-actions">
              <button type="submit" className="mini-btn primary" disabled={saving}>
                Save
              </button>
              <button type="button" className="mini-btn" onClick={cancelEdit} disabled={saving}>
                Cancel
              </button>
            </div>
            {error && <span className="rename-error">{error}</span>}
          </form>
        ) : (
          <button type="button" className="profile-btn" onClick={beginEdit}>
            <span className="profile-left">
              <span
                className="swatch"
                style={{ backgroundColor: self?.color ?? "#D8D5CC" }}
                aria-hidden="true"
              />
              <span className="profile-name">
                {self ? self.displayName : "Set display name"}
              </span>
            </span>
            <span className="profile-edit">Edit</span>
          </button>
        )}
      </div>
    </aside>
  );
}
