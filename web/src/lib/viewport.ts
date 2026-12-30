import { BOARD_HEIGHT, BOARD_WIDTH } from "../types/protocol";

export const CELL_SIZE = 24;
export const BOARD_PIXEL_WIDTH = BOARD_WIDTH * CELL_SIZE;
export const BOARD_PIXEL_HEIGHT = BOARD_HEIGHT * CELL_SIZE;
export const FRAME_PADDING = 14;
export const MAX_SCALE = 4.5;

export interface Camera {
  tx: number;
  ty: number;
  scale: number;
  minScale: number;
  maxScale: number;
  fitScale: number;
}

export interface CellCoord {
  x: number;
  y: number;
  id: number;
}

export function fitViewport(viewportWidth: number, viewportHeight: number): Camera {
  const safeW = Math.max(1, viewportWidth);
  const safeH = Math.max(1, viewportHeight);

  // Leave breathing room for floating HUD pills on desktop and narrow viewports.
  const horizMargin = safeW < 640 ? 28 : 96;
  const vertMargin = safeH < 640 ? 132 : 164;

  const usableW = Math.max(160, safeW - horizMargin);
  const usableH = Math.max(120, safeH - vertMargin);

  const worldW = BOARD_PIXEL_WIDTH + FRAME_PADDING * 2;
  const worldH = BOARD_PIXEL_HEIGHT + FRAME_PADDING * 2;

  const fitScale = Math.min(usableW / worldW, usableH / worldH);
  const minScale = Math.max(0.25, fitScale * 0.85);
  const maxScale = Math.max(MAX_SCALE, fitScale * 2.5);

  const tx = (safeW - BOARD_PIXEL_WIDTH * fitScale) / 2;
  const ty = (safeH - BOARD_PIXEL_HEIGHT * fitScale) / 2;

  return { tx, ty, scale: fitScale, minScale, maxScale, fitScale };
}

export function screenToCell(sx: number, sy: number, camera: Camera): CellCoord | null {
  const wx = (sx - camera.tx) / camera.scale;
  const wy = (sy - camera.ty) / camera.scale;

  const x = Math.floor(wx / CELL_SIZE);
  const y = Math.floor(wy / CELL_SIZE);

  if (x < 0 || x >= BOARD_WIDTH || y < 0 || y >= BOARD_HEIGHT) {
    return null;
  }
  return { x, y, id: y * BOARD_WIDTH + x };
}

export function cellToScreen(cx: number, cy: number, camera: Camera): { sx: number; sy: number } {
  return {
    sx: camera.tx + cx * CELL_SIZE * camera.scale,
    sy: camera.ty + cy * CELL_SIZE * camera.scale,
  };
}

export function zoomAtPoint(camera: Camera, sx: number, sy: number, factor: number): Camera {
  const rawScale = camera.scale * factor;
  const nextScale = clamp(rawScale, camera.minScale, camera.maxScale);
  if (nextScale === camera.scale) return camera;

  // Keep world coordinate under (sx, sy) pinned in place.
  const wx = (sx - camera.tx) / camera.scale;
  const wy = (sy - camera.ty) / camera.scale;

  return {
    ...camera,
    scale: nextScale,
    tx: sx - wx * nextScale,
    ty: sy - wy * nextScale,
  };
}

export function clamp(val: number, min: number, max: number): number {
  return Math.min(max, Math.max(min, val));
}
