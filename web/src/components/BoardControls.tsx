import { useEffect, useRef, useState } from "react";

interface BoardControlsProps {
  zoomPercent: number;
  onZoomIn: () => void;
  onZoomOut: () => void;
  onFit: () => void;
}

export function BoardControls({
  zoomPercent,
  onZoomIn,
  onZoomOut,
  onFit,
}: BoardControlsProps) {
  const [open, setOpen] = useState(false);
  const wrapRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    if (!open) return;
    const onDocClick = (e: MouseEvent) => {
      if (wrapRef.current && !wrapRef.current.contains(e.target as Node)) {
        setOpen(false);
      }
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setOpen(false);
    };
    document.addEventListener("mousedown", onDocClick);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("mousedown", onDocClick);
      document.removeEventListener("keydown", onKey);
    };
  }, [open]);

  return (
    <div className="controls-wrap" ref={wrapRef}>
      {open && (
        <div className="hud-pill rules-popover" role="dialog" aria-label="Board rules">
          <p className="rules-title">Rules</p>
          <ul className="rules-list">
            <li>Click any unclaimed or unlocked tile to capture it.</li>
            <li>Each capture grants a <strong>5s shield</strong> (diagonal hatch).</li>
            <li>Players share a <strong>0.6s cooldown</strong> between captures.</li>
            <li>Drag to pan, scroll/pinch to zoom, arrows + Enter for keyboard.</li>
          </ul>
          <p className="rules-note">Open a second tab to test real-time races.</p>
        </div>
      )}

      <div className="hud-pill board-controls" role="group" aria-label="Board zoom controls">
        <button type="button" className="ctrl-btn" onClick={onZoomOut} aria-label="Zoom out">
          −
        </button>
        <span className="ctrl-zoom tabular-stat">{zoomPercent}%</span>
        <button type="button" className="ctrl-btn" onClick={onZoomIn} aria-label="Zoom in">
          +
        </button>
        <span className="hud-divider" aria-hidden="true" />
        <button type="button" className="ctrl-btn ctrl-fit" onClick={onFit}>
          Fit
        </button>
        <span className="hud-divider" aria-hidden="true" />
        <button
          type="button"
          className="ctrl-btn"
          onClick={() => setOpen((v) => !v)}
          aria-expanded={open}
          aria-label="Toggle rules"
        >
          ?
        </button>
      </div>
    </div>
  );
}
