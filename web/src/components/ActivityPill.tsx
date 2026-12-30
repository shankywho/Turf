import { useEffect, useState } from "react";
import type { ActivityEntry } from "../state/boardStore";

interface ActivityPillProps {
  activity: ActivityEntry | null;
}

const FADE_AFTER_MS = 3500;

export function ActivityPill({ activity }: ActivityPillProps) {
  const [visible, setVisible] = useState(false);

  useEffect(() => {
    if (!activity) {
      setVisible(false);
      return;
    }
    setVisible(true);
    const timer = setTimeout(() => setVisible(false), FADE_AFTER_MS);
    return () => clearTimeout(timer);
  }, [activity]);

  if (!activity || !visible) return null;

  return (
    <div className="hud-pill activity-pill" aria-hidden="true">
      <span
        className="swatch"
        style={{ backgroundColor: activity.actorColor }}
      />
      <span className="activity-text">
        <strong>{activity.actorName}</strong>{" "}
        {activity.prevOwnerName
          ? `stole #${activity.blockId} from ${activity.prevOwnerName}`
          : `claimed #${activity.blockId}`}
      </span>
    </div>
  );
}
