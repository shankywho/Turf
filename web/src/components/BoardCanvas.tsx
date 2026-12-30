import {
  forwardRef,
  useCallback,
  useEffect,
  useImperativeHandle,
  useRef,
} from "react";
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

    const draw = useCallback(() => {
      const canvas = canvasRef.current;
      if (!canvas) return;
      const ctx = canvas.getContext("2d");
      if (!ctx) return;

      const { w, h } = sizeRef.current;
      const cam = cameraRef.current;
      const dpr = window.devicePixelRatio || 1;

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
      ctx.shadowBlur = 24 / cam.scale;
      ctx.shadowOffsetY = 8 / cam.scale;
      ctx.fillStyle = "#FAF9F6";
      roundRect(ctx, fx, fy, fw, fh, 10);
      ctx.fill();
      ctx.restore();

      ctx.strokeStyle = "#E2E0D8";
      ctx.lineWidth = Math.max(0.75, 1 / cam.scale);
      roundRect(ctx, fx, fy, fw, fh, 10);
      ctx.stroke();

      // Draw unclaimed base surface
      ctx.fillStyle = "#F2F0EA";
      ctx.fillRect(0, 0, BOARD_PIXEL_WIDTH, BOARD_PIXEL_HEIGHT);

      // Render tiles
      const blocks = store.blocks;
      for (let i = 0; i < blocks.length; i++) {
        const b = blocks[i];
        if (!b.ownerId) continue;
        const owner = store.users.get(b.ownerId);
        if (!owner) continue;
        ctx.fillStyle = owner.color;
        ctx.fillRect(b.x * CELL_SIZE, b.y * CELL_SIZE, CELL_SIZE, CELL_SIZE);
      }

      // Hairline grid lines
      ctx.strokeStyle = "rgba(31, 30, 26, 0.08)";
      ctx.lineWidth = Math.max(0.5, 0.85 / cam.scale);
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
        ctx.lineWidth = Math.max(1.25, 2 / cam.scale);
        ctx.strokeRect(
          b.x * CELL_SIZE + 0.75 / cam.scale,
          b.y * CELL_SIZE + 0.75 / cam.scale,
          CELL_SIZE - 1.5 / cam.scale,
          CELL_SIZE - 1.5 / cam.scale,
        );
      }

      ctx.restore();
    }, [store]);

    const applyZoom = useCallback(
      (factor: number, sx?: number, sy?: number) => {
        const { w, h } = sizeRef.current;
        const cx = sx ?? w / 2;
        const cy = sy ?? h / 2;
        cameraRef.current = zoomAtPoint(cameraRef.current, cx, cy, factor);
        reportZoom(cameraRef.current);
        draw();
      },
      [draw, reportZoom],
    );

    const resetView = useCallback(() => {
      const { w, h } = sizeRef.current;
      cameraRef.current = fitViewport(w, h);
      reportZoom(cameraRef.current);
      draw();
    }, [draw, reportZoom]);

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
        draw();
      };

      const observer = new ResizeObserver(resize);
      observer.observe(canvas);
      resize();

      const unsub = store.subscribeRender(draw);
      return () => {
        observer.disconnect();
        unsub();
      };
    }, [draw, reportZoom, store]);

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
          draw();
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
