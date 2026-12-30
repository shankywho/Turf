import {
  forwardRef,
  useCallback,
  useEffect,
  useImperativeHandle,
  useRef,
} from "react";
import {
  dampedShakeOffset,
  drawPendingRing,
  drawRipple,
  drawShieldOverlay,
  easeOutCubic,
} from "../lib/animations";
import { contrastInk, hexToRgba } from "../lib/color";
import {
  BOARD_PIXEL_HEIGHT,
  BOARD_PIXEL_WIDTH,
  CELL_SIZE,
  FRAME_PADDING,
  fitViewport,
  screenToCell,
  zoomAtPoint,
  type Camera,
} from "../lib/viewport";
import { BOARD_HEIGHT, BOARD_WIDTH } from "../types/protocol";
import type { BoardStore } from "../state/boardStore";

const DRAG_THRESHOLD_PX = 5;
const REJECT_FLASH_COLOR = "#B44332";

export interface BoardCanvasHandle {
  zoomIn: () => void;
  zoomOut: () => void;
  resetView: () => void;
}

interface BoardCanvasProps {
  store: BoardStore;
  onCapture: (blockId: number) => void;
  onZoomChange?: (zoomPercent: number) => void;
}

interface ActivePointer {
  id: number;
  x: number;
  y: number;
}

export const BoardCanvas = forwardRef<BoardCanvasHandle, BoardCanvasProps>(
  function BoardCanvas({ store, onCapture, onZoomChange }, ref) {
    const canvasRef = useRef<HTMLCanvasElement | null>(null);
    const cameraRef = useRef<Camera>(fitViewport(window.innerWidth, window.innerHeight));
    const sizeRef = useRef<{ w: number; h: number }>({
      w: window.innerWidth,
      h: window.innerHeight,
    });
    const hasInitializedCamera = useRef(false);
    const rafRef = useRef<number | null>(null);
    const reducedMotionRef = useRef(false);

    const pointersRef = useRef<Map<number, ActivePointer>>(new Map());
    const dragStartRef = useRef<{ x: number; y: number; tx: number; ty: number; moved: boolean } | null>(null);
    const pinchDistRef = useRef<number | null>(null);

    const reportZoom = useCallback(
      (cam: Camera) => {
        if (!onZoomChange) return;
        const pct = Math.round((cam.scale / cam.fitScale) * 100);
        onZoomChange(pct);
      },
      [onZoomChange],
    );

    const drawFrame = useCallback(() => {
      const canvas = canvasRef.current;
      if (!canvas) return false;
      const ctx = canvas.getContext("2d");
      if (!ctx) return false;

      const nowMs = Date.now();
      const serverNow = store.estimatedServerNowMs();
      const shieldDuration = store.rules.shieldMs || 5000;
      const reducedMotion = reducedMotionRef.current;

      const { w, h } = sizeRef.current;
      const cam = cameraRef.current;
      const invScale = 1 / cam.scale;
      const dpr = window.devicePixelRatio || 1;
      const screenCellSize = CELL_SIZE * cam.scale;

      // Index active pops and shakes by blockId for O(1) lookup during tile pass.
      store.pruneExpiredEffects(nowMs);
      const popByBlock = new Map<number, number>();
      if (!reducedMotion) {
        for (const p of store.pops) {
          popByBlock.set(p.blockId, (nowMs - p.startedAtMs) / p.durationMs);
        }
      }
      const shakeByBlock = new Map<number, number>();
      for (const s of store.shakes) {
        shakeByBlock.set(s.blockId, (nowMs - s.startedAtMs) / s.durationMs);
      }

      ctx.save();
      ctx.setTransform(dpr, 0, 0, dpr, 0, 0);

      // Warm paper background
      ctx.fillStyle = "#F6F5F1";
      ctx.fillRect(0, 0, w, h);

      // Camera transform
      ctx.translate(cam.tx, cam.ty);
      ctx.scale(cam.scale, cam.scale);

      // Outer matte board frame with subtle whisper shadow
      const fx = -FRAME_PADDING;
      const fy = -FRAME_PADDING;
      const fw = BOARD_PIXEL_WIDTH + FRAME_PADDING * 2;
      const fh = BOARD_PIXEL_HEIGHT + FRAME_PADDING * 2;

      ctx.save();
      ctx.shadowColor = "rgba(31, 30, 26, 0.08)";
      ctx.shadowBlur = 24 * invScale;
      ctx.shadowOffsetY = 8 * invScale;
      ctx.fillStyle = "#FAF9F6";
      roundRect(ctx, fx, fy, fw, fh, 10);
      ctx.fill();
      ctx.restore();

      ctx.strokeStyle = "#E2E0D8";
      ctx.lineWidth = Math.max(0.75, invScale);
      roundRect(ctx, fx, fy, fw, fh, 10);
      ctx.stroke();

      // Unclaimed base surface
      ctx.fillStyle = "#F2F0EA";
      ctx.fillRect(0, 0, BOARD_PIXEL_WIDTH, BOARD_PIXEL_HEIGHT);

      // Render claimed tiles
      let anyShieldActive = false;
      const blocks = store.blocks;
      const selfId = store.self?.id ?? null;

      for (let i = 0; i < blocks.length; i++) {
        const b = blocks[i];
        if (!b.ownerId) continue;
        const owner = store.users.get(b.ownerId);
        if (!owner) continue;

        const shakeProgress = shakeByBlock.get(b.id);
        const popProgress = popByBlock.get(b.id);

        const shakeX = !reducedMotion && shakeProgress !== undefined ? dampedShakeOffset(shakeProgress) : 0;
        const scale = popProgress !== undefined ? 0.86 + 0.14 * easeOutCubic(popProgress) : 1;

        const px = b.x * CELL_SIZE + shakeX;
        const py = b.y * CELL_SIZE;

        if (scale !== 1) {
          const drawSize = CELL_SIZE * scale;
          const offset = (CELL_SIZE - drawSize) / 2;
          ctx.fillStyle = owner.color;
          ctx.fillRect(px + offset, py + offset, drawSize, drawSize);
        } else {
          ctx.fillStyle = owner.color;
          ctx.fillRect(px, py, CELL_SIZE, CELL_SIZE);
        }

        // Subtle own-tile inset keyline for colorblind & crowded-board clarity
        if (selfId && b.ownerId === selfId) {
          const ink = contrastInk(owner.color);
          ctx.strokeStyle = hexToRgba(ink, 0.45);
          ctx.lineWidth = Math.max(1.0, 1.5 * invScale);
          ctx.strokeRect(
            px + 2 * invScale,
            py + 2 * invScale,
            CELL_SIZE - 4 * invScale,
            CELL_SIZE - 4 * invScale,
          );
        }

        // Shield countdown hatch + progress bar
        if (b.lockedUntilMs > serverNow) {
          anyShieldActive = true;
          const ratio = (b.lockedUntilMs - serverNow) / shieldDuration;
          drawShieldOverlay(ctx, b.x, b.y, owner.color, ratio, invScale);
        }

        // Subtle owner initial when zoomed in sufficiently
        if (screenCellSize >= 26) {
          const initial = owner.displayName.trim().charAt(0).toUpperCase();
          if (initial) {
            ctx.fillStyle = hexToRgba(contrastInk(owner.color), 0.78);
            ctx.font = `600 ${Math.round(CELL_SIZE * 0.42)}px -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif`;
            ctx.textAlign = "center";
            ctx.textBaseline = "middle";
            ctx.fillText(initial, px + CELL_SIZE / 2, py + CELL_SIZE / 2 + 0.5);
          }
        }
      }

      // Hairline grid lines
      ctx.strokeStyle = "rgba(31, 30, 26, 0.08)";
      ctx.lineWidth = Math.max(0.5, 0.85 * invScale);
      ctx.beginPath();
      for (let x = 0; x <= BOARD_WIDTH; x++) {
        const px = x * CELL_SIZE;
        ctx.moveTo(px, 0);
        ctx.lineTo(px, BOARD_PIXEL_HEIGHT);
      }
      for (let y = 0; y <= BOARD_HEIGHT; y++) {
        const py = y * CELL_SIZE;
        ctx.moveTo(0, py);
        ctx.lineTo(BOARD_PIXEL_WIDTH, py);
      }
      ctx.stroke();

      // Pending optimistic rings (never solid fill before ACK/delta)
      for (const [blockId, pending] of store.pendingBlocks) {
        const b = blocks[blockId];
        if (!b) continue;
        drawPendingRing(ctx, b.x, b.y, pending.color, nowMs, invScale, reducedMotion);
      }

      // Conflict rejection rust-red flash borders
      for (const [blockId, progress] of shakeByBlock) {
        const b = blocks[blockId];
        if (!b) continue;
        const alpha = (1 - progress) * 0.9;
        const shakeX = reducedMotion ? 0 : dampedShakeOffset(progress);
        ctx.strokeStyle = hexToRgba(REJECT_FLASH_COLOR, alpha);
        ctx.lineWidth = Math.max(1.8, 2.6 * invScale);
        ctx.strokeRect(
          b.x * CELL_SIZE + shakeX + 1 * invScale,
          b.y * CELL_SIZE + 1 * invScale,
          CELL_SIZE - 2 * invScale,
          CELL_SIZE - 2 * invScale,
        );
      }

      // Remote capture expanding hairline ripples
      if (!reducedMotion) {
        for (const r of store.ripples) {
          const b = blocks[r.blockId];
          if (!b) continue;
          const progress = (nowMs - r.startedAtMs) / r.durationMs;
          drawRipple(ctx, b.x, b.y, r.color, progress, invScale);
        }
      }

      // Hover & keyboard focus outlines
      const activeIds: number[] = [];
      if (store.hoveredBlockId !== null) activeIds.push(store.hoveredBlockId);
      if (store.focusedBlockId !== null && store.focusedBlockId !== store.hoveredBlockId) {
        activeIds.push(store.focusedBlockId);
      }
      for (const id of activeIds) {
        const b = blocks[id];
        if (!b) continue;
        ctx.strokeStyle = "#1F1E1A";
        ctx.lineWidth = Math.max(1.25, 2 * invScale);
        ctx.strokeRect(
          b.x * CELL_SIZE + 0.75 * invScale,
          b.y * CELL_SIZE + 0.75 * invScale,
          CELL_SIZE - 1.5 * invScale,
          CELL_SIZE - 1.5 * invScale,
        );
      }

      ctx.restore();

      const hasEffects =
        store.pendingBlocks.size > 0 ||
        store.ripples.length > 0 ||
        store.pops.length > 0 ||
        store.shakes.length > 0 ||
        anyShieldActive;
      return hasEffects;
    }, [store]);

    // On-demand RAF scheduler: drops to 0 idle ticks when no animation/shield is active.
    const scheduleDraw = useCallback(() => {
      if (rafRef.current !== null) return;
      rafRef.current = window.requestAnimationFrame(() => {
        rafRef.current = null;
        const keepRunning = drawFrame();
        if (keepRunning) {
          scheduleDraw();
        }
      });
    }, [drawFrame]);

    const applyZoom = useCallback(
      (factor: number, sx?: number, sy?: number) => {
        const { w, h } = sizeRef.current;
        const cx = sx ?? w / 2;
        const cy = sy ?? h / 2;
        cameraRef.current = zoomAtPoint(cameraRef.current, cx, cy, factor);
        reportZoom(cameraRef.current);
        scheduleDraw();
      },
      [scheduleDraw, reportZoom],
    );

    const resetView = useCallback(() => {
      const { w, h } = sizeRef.current;
      cameraRef.current = fitViewport(w, h);
      reportZoom(cameraRef.current);
      scheduleDraw();
    }, [scheduleDraw, reportZoom]);

    useImperativeHandle(
      ref,
      () => ({
        zoomIn: () => applyZoom(1.25),
        zoomOut: () => applyZoom(1 / 1.25),
        resetView,
      }),
      [applyZoom, resetView],
    );

    useEffect(() => {
      const mq = window.matchMedia("(prefers-reduced-motion: reduce)");
      reducedMotionRef.current = mq.matches;
      const onChange = (e: MediaQueryListEvent) => {
        reducedMotionRef.current = e.matches;
        scheduleDraw();
      };
      mq.addEventListener("change", onChange);
      return () => mq.removeEventListener("change", onChange);
    }, [scheduleDraw]);

    useEffect(() => {
      const canvas = canvasRef.current;
      if (!canvas) return;

      const resize = () => {
        const rect = canvas.getBoundingClientRect();
        const w = Math.max(1, rect.width);
        const h = Math.max(1, rect.height);
        const dpr = window.devicePixelRatio || 1;
        sizeRef.current = { w, h };
        canvas.width = Math.round(w * dpr);
        canvas.height = Math.round(h * dpr);

        if (!hasInitializedCamera.current) {
          cameraRef.current = fitViewport(w, h);
          hasInitializedCamera.current = true;
          reportZoom(cameraRef.current);
        } else {
          const updatedFit = fitViewport(w, h);
          cameraRef.current = {
            ...cameraRef.current,
            fitScale: updatedFit.fitScale,
            minScale: updatedFit.minScale,
            maxScale: updatedFit.maxScale,
          };
        }
        scheduleDraw();
      };

      const observer = new ResizeObserver(resize);
      observer.observe(canvas);
      resize();

      const unsub = store.subscribeRender(scheduleDraw);
      return () => {
        observer.disconnect();
        unsub();
        if (rafRef.current !== null) {
          window.cancelAnimationFrame(rafRef.current);
          rafRef.current = null;
        }
      };
    }, [scheduleDraw, reportZoom, store]);

    // Non-passive wheel listener for smooth anchored zoom
    useEffect(() => {
      const canvas = canvasRef.current;
      if (!canvas) return;

      const handleWheel = (e: WheelEvent) => {
        e.preventDefault();
        const rect = canvas.getBoundingClientRect();
        const sx = e.clientX - rect.left;
        const sy = e.clientY - rect.top;
        const delta = e.deltaMode === 1 ? e.deltaY * 16 : e.deltaY;
        const factor = Math.exp(-delta * 0.0018);
        applyZoom(factor, sx, sy);
      };

      canvas.addEventListener("wheel", handleWheel, { passive: false });
      return () => canvas.removeEventListener("wheel", handleWheel);
    }, [applyZoom]);

    const handlePointerDown = (e: React.PointerEvent<HTMLCanvasElement>) => {
      if (e.button !== 0 && e.pointerType === "mouse") return;
      const canvas = canvasRef.current;
      if (!canvas) return;
      canvas.setPointerCapture(e.pointerId);
      pointersRef.current.set(e.pointerId, { id: e.pointerId, x: e.clientX, y: e.clientY });

      if (pointersRef.current.size === 1) {
        dragStartRef.current = {
          x: e.clientX,
          y: e.clientY,
          tx: cameraRef.current.tx,
          ty: cameraRef.current.ty,
          moved: false,
        };
        pinchDistRef.current = null;
      } else if (pointersRef.current.size === 2) {
        const [a, b] = Array.from(pointersRef.current.values());
        pinchDistRef.current = Math.hypot(b.x - a.x, b.y - a.y);
        if (dragStartRef.current) dragStartRef.current.moved = true;
      }
    };

    const handlePointerMove = (e: React.PointerEvent<HTMLCanvasElement>) => {
      const canvas = canvasRef.current;
      if (!canvas) return;
      const rect = canvas.getBoundingClientRect();

      if (pointersRef.current.has(e.pointerId)) {
        pointersRef.current.set(e.pointerId, { id: e.pointerId, x: e.clientX, y: e.clientY });
      }

      if (pointersRef.current.size === 2) {
        const [a, b] = Array.from(pointersRef.current.values());
        const dist = Math.hypot(b.x - a.x, b.y - a.y);
        if (pinchDistRef.current && pinchDistRef.current > 0) {
          const factor = dist / pinchDistRef.current;
          const midX = (a.x + b.x) / 2 - rect.left;
          const midY = (a.y + b.y) / 2 - rect.top;
          applyZoom(factor, midX, midY);
        }
        pinchDistRef.current = dist;
        return;
      }

      if (dragStartRef.current && pointersRef.current.size === 1) {
        const dx = e.clientX - dragStartRef.current.x;
        const dy = e.clientY - dragStartRef.current.y;
        if (Math.hypot(dx, dy) > DRAG_THRESHOLD_PX) {
          dragStartRef.current.moved = true;
        }
        if (dragStartRef.current.moved) {
          cameraRef.current = {
            ...cameraRef.current,
            tx: dragStartRef.current.tx + dx,
            ty: dragStartRef.current.ty + dy,
          };
          scheduleDraw();
          return;
        }
      }

      const cell = screenToCell(e.clientX - rect.left, e.clientY - rect.top, cameraRef.current);
      store.setHoveredBlock(cell ? cell.id : null);
    };

    const handlePointerUp = (e: React.PointerEvent<HTMLCanvasElement>) => {
      const canvas = canvasRef.current;
      if (canvas?.hasPointerCapture(e.pointerId)) {
        canvas.releasePointerCapture(e.pointerId);
      }

      const drag = dragStartRef.current;
      const wasSingle = pointersRef.current.size === 1;
      pointersRef.current.delete(e.pointerId);

      if (pointersRef.current.size < 2) {
        pinchDistRef.current = null;
      }

      if (wasSingle && drag && !drag.moved && canvas) {
        const rect = canvas.getBoundingClientRect();
        const cell = screenToCell(e.clientX - rect.left, e.clientY - rect.top, cameraRef.current);
        if (cell) {
          store.setFocusedBlock(cell.id);
          onCapture(cell.id);
        }
      }

      if (pointersRef.current.size === 0) {
        dragStartRef.current = null;
      }
    };

    const handlePointerLeave = () => {
      if (pointersRef.current.size === 0) {
        store.setHoveredBlock(null);
      }
    };

    const handleKeyDown = (e: React.KeyboardEvent<HTMLCanvasElement>) => {
      const currentId = store.focusedBlockId ?? 0;
      const cx = currentId % BOARD_WIDTH;
      const cy = Math.floor(currentId / BOARD_WIDTH);

      switch (e.key) {
        case "ArrowRight":
          e.preventDefault();
          store.setFocusedBlock(cy * BOARD_WIDTH + Math.min(BOARD_WIDTH - 1, cx + 1));
          break;
        case "ArrowLeft":
          e.preventDefault();
          store.setFocusedBlock(cy * BOARD_WIDTH + Math.max(0, cx - 1));
          break;
        case "ArrowDown":
          e.preventDefault();
          store.setFocusedBlock(Math.min(BOARD_HEIGHT - 1, cy + 1) * BOARD_WIDTH + cx);
          break;
        case "ArrowUp":
          e.preventDefault();
          store.setFocusedBlock(Math.max(0, cy - 1) * BOARD_WIDTH + cx);
          break;
        case "Enter":
        case " ":
          e.preventDefault();
          if (store.focusedBlockId !== null) {
            onCapture(store.focusedBlockId);
          }
          break;
        case "+":
        case "=":
          e.preventDefault();
          applyZoom(1.25);
          break;
        case "-":
        case "_":
          e.preventDefault();
          applyZoom(1 / 1.25);
          break;
        case "0":
          e.preventDefault();
          resetView();
          break;
        case "Escape":
          store.setFocusedBlock(null);
          break;
      }
    };

    return (
      <canvas
        ref={canvasRef}
        className="board-canvas"
        tabIndex={0}
        role="application"
        aria-label="Turf 40 by 25 territory board. Use arrow keys to select a tile, Enter or Space to capture, plus and minus to zoom, 0 to fit."
        onPointerDown={handlePointerDown}
        onPointerMove={handlePointerMove}
        onPointerUp={handlePointerUp}
        onPointerCancel={handlePointerUp}
        onPointerLeave={handlePointerLeave}
        onKeyDown={handleKeyDown}
      />
    );
  },
);

function roundRect(
  ctx: CanvasRenderingContext2D,
  x: number,
  y: number,
  w: number,
  h: number,
  r: number,
): void {
  ctx.beginPath();
  ctx.moveTo(x + r, y);
  ctx.lineTo(x + w - r, y);
  ctx.quadraticCurveTo(x + w, y, x + w, y + r);
  ctx.lineTo(x + w, y + h - r);
  ctx.quadraticCurveTo(x + w, y + h, x + w - r, y + h);
  ctx.lineTo(x + r, y + h);
  ctx.quadraticCurveTo(x, y + h, x, y + h - r);
  ctx.lineTo(x, y + r);
  ctx.quadraticCurveTo(x, y, x + r, y);
  ctx.closePath();
}
