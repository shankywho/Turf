import { describe, expect, it } from "vitest";
import {
  BOARD_PIXEL_HEIGHT,
  BOARD_PIXEL_WIDTH,
  CELL_SIZE,
  cellToScreen,
  fitViewport,
  screenToCell,
  zoomAtPoint,
} from "./viewport";

describe("viewport math", () => {
  it("fits the full 40x25 board centered in desktop and mobile viewports", () => {
    const desktop = fitViewport(1440, 900);
    expect(desktop.scale).toBeGreaterThan(0);
    expect(desktop.tx).toBeGreaterThan(0);
    expect(desktop.ty).toBeGreaterThan(0);

    const rightEdge = desktop.tx + BOARD_PIXEL_WIDTH * desktop.scale;
    const bottomEdge = desktop.ty + BOARD_PIXEL_HEIGHT * desktop.scale;
    expect(rightEdge).toBeLessThan(1440);
    expect(bottomEdge).toBeLessThan(900);

    const mobile = fitViewport(390, 844);
    expect(mobile.tx + BOARD_PIXEL_WIDTH * mobile.scale).toBeLessThan(390);
  });

  it("round-trips screenToCell and cellToScreen accurately", () => {
    const cam = fitViewport(1280, 800);
    const { sx, sy } = cellToScreen(17, 12, cam);
    // Sample inside cell center
    const hit = screenToCell(sx + (CELL_SIZE * cam.scale) / 2, sy + (CELL_SIZE * cam.scale) / 2, cam);
    expect(hit).toEqual({ x: 17, y: 12, id: 12 * 40 + 17 });

    // Outside board bounds returns null
    expect(screenToCell(cam.tx - 10, cam.ty - 10, cam)).toBeNull();
    expect(screenToCell(cam.tx + BOARD_PIXEL_WIDTH * cam.scale + 10, cam.ty, cam)).toBeNull();
  });

  it("keeps the anchor point fixed when zooming and clamps scale bounds", () => {
    const cam = fitViewport(1280, 800);
    const anchorX = 640;
    const anchorY = 400;
    const worldBeforeX = (anchorX - cam.tx) / cam.scale;
    const worldBeforeY = (anchorY - cam.ty) / cam.scale;

    const zoomed = zoomAtPoint(cam, anchorX, anchorY, 2.0);
    const worldAfterX = (anchorX - zoomed.tx) / zoomed.scale;
    const worldAfterY = (anchorY - zoomed.ty) / zoomed.scale;

    expect(worldAfterX).toBeCloseTo(worldBeforeX, 6);
    expect(worldAfterY).toBeCloseTo(worldBeforeY, 6);

    const maxed = zoomAtPoint(cam, anchorX, anchorY, 100);
    expect(maxed.scale).toBe(cam.maxScale);

    const mined = zoomAtPoint(cam, anchorX, anchorY, 0.001);
    expect(mined.scale).toBe(cam.minScale);
  });
});
