import { CELL_SIZE } from "./viewport";
import { contrastInk, hexToRgba } from "./color";

export function easeOutCubic(t: number): number {
  const clamped = Math.min(1, Math.max(0, t));
  return 1 - Math.pow(1 - clamped, 3);
}

export function dampedShakeOffset(progress: number): number {
  if (progress <= 0 || progress >= 1) return 0;
  return Math.sin(progress * Math.PI * 5) * (1 - progress) * 3.0;
}

/**
 * Draws a subtle diagonal 45° shield hatch and delicate top progress bar on protected tiles.
 */
export function drawShieldOverlay(
  ctx: CanvasRenderingContext2D,
  x: number,
  y: number,
  ownerHex: string,
  remainingRatio: number,
  invScale: number,
): void {
  const px = x * CELL_SIZE;
  const py = y * CELL_SIZE;
  const ratio = Math.min(1, Math.max(0, remainingRatio));
  const ink = contrastInk(ownerHex);
  const hatchAlpha = ink === "#FAF9F6" ? 0.22 : 0.14;

  ctx.save();
  ctx.beginPath();
  ctx.rect(px, py, CELL_SIZE, CELL_SIZE);
  ctx.clip();

  ctx.strokeStyle = hexToRgba(ink, hatchAlpha);
  ctx.lineWidth = Math.max(0.7, 1.0 * invScale);
  ctx.beginPath();
  const step = 6;
  for (let offset = -CELL_SIZE; offset <= CELL_SIZE * 2; offset += step) {
    ctx.moveTo(px + offset, py + CELL_SIZE);
    ctx.lineTo(px + offset + CELL_SIZE, py);
  }
  ctx.stroke();

  // Top progress hairline counting down remaining shield duration
  ctx.fillStyle = hexToRgba(ink, 0.72);
  ctx.fillRect(px, py, CELL_SIZE * ratio, Math.max(1.5, 2.2 * invScale));

  ctx.restore();
}

/**
 * Draws a pulsing dashed outline for pending optimistic clicks (never a solid fill).
 */
export function drawPendingRing(
  ctx: CanvasRenderingContext2D,
  x: number,
  y: number,
  color: string,
  nowMs: number,
  invScale: number,
  reducedMotion: boolean,
): void {
  const px = x * CELL_SIZE;
  const py = y * CELL_SIZE;
  const pulse = reducedMotion ? 0.9 : 0.55 + 0.45 * Math.sin((nowMs / 180) * Math.PI);

  ctx.save();
  ctx.fillStyle = hexToRgba(color, reducedMotion ? 0.14 : 0.08 + 0.12 * pulse);
  ctx.fillRect(px, py, CELL_SIZE, CELL_SIZE);

  ctx.strokeStyle = hexToRgba(color, 0.85);
  ctx.lineWidth = Math.max(1.5, 2.2 * invScale);
  ctx.setLineDash([4, 3]);
  ctx.lineDashOffset = reducedMotion ? 0 : -(nowMs / 80);
  ctx.strokeRect(
    px + 1 * invScale,
    py + 1 * invScale,
    CELL_SIZE - 2 * invScale,
    CELL_SIZE - 2 * invScale,
  );
  ctx.restore();
}

/**
 * Draws expanding hairline rings for remote captures.
 */
export function drawRipple(
  ctx: CanvasRenderingContext2D,
  x: number,
  y: number,
  color: string,
  progress: number,
  invScale: number,
): void {
  const eased = easeOutCubic(progress);
  const cx = x * CELL_SIZE + CELL_SIZE / 2;
  const cy = y * CELL_SIZE + CELL_SIZE / 2;
  const radius = CELL_SIZE * (0.45 + eased * 1.15);
  const alpha = (1 - eased) * 0.7;

  ctx.save();
  ctx.strokeStyle = hexToRgba(color, alpha);
  ctx.lineWidth = Math.max(1.0, (2.2 - 1.2 * eased) * invScale);
  ctx.beginPath();
  ctx.arc(cx, cy, radius, 0, Math.PI * 2);
  ctx.stroke();
  ctx.restore();
}
