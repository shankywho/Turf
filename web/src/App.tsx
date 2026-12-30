import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { ActivityPill } from "./components/ActivityPill";
import { BoardCanvas, type BoardCanvasHandle } from "./components/BoardCanvas";
import { BoardControls } from "./components/BoardControls";
import { InspectorPill } from "./components/InspectorPill";
import { LeaderboardCard } from "./components/LeaderboardCard";
import { ReconnectBanner } from "./components/ReconnectBanner";
import { TopStatusPill } from "./components/TopStatusPill";
import { WSClient } from "./lib/wsClient";
import { BoardStore } from "./state/boardStore";
import type { User } from "./types/protocol";

export function App() {
  const storeRef = useRef<BoardStore | null>(null);
  if (!storeRef.current) {
    storeRef.current = new BoardStore();
  }
  const store = storeRef.current;

  const clientRef = useRef<WSClient | null>(null);
  const canvasRef = useRef<BoardCanvasHandle | null>(null);
  const [zoomPercent, setZoomPercent] = useState(100);

  const snap = useSyncExternalStore(store.subscribe, store.getSnapshot, store.getSnapshot);

  useEffect(() => {
    const client = new WSClient(store);
    clientRef.current = client;
    client.start();
    return () => {
      client.dispose();
      clientRef.current = null;
    };
  }, [store]);

  const handleCapture = useCallback((blockId: number) => {
    void clientRef.current?.captureBlock(blockId);
  }, []);

  const handleRename = useCallback(async (displayName: string): Promise<User> => {
    if (!clientRef.current) {
      throw new Error("Connection unavailable");
    }
    return clientRef.current.renameSelf(displayName);
  }, []);

  const leaderboard = useMemo(
    () => store.computeLeaderboard(5),
    // Recompute whenever board snapshot version bumps.
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [store, snap.version],
  );

  const activeInspectorBlockId = snap.hoveredBlockId ?? snap.focusedBlockId;

  return (
    <div className="turf-workspace">
      <BoardCanvas
        ref={canvasRef}
        store={store}
        onCapture={handleCapture}
        onZoomChange={setZoomPercent}
      />

      <TopStatusPill
        connectionState={snap.connectionState}
        onlineCount={snap.onlineCount}
        claimedCount={snap.claimedCount}
        totalBlocks={snap.totalBlocks}
      />

      <ReconnectBanner connectionState={snap.connectionState} />

      <LeaderboardCard
        entries={leaderboard}
        claimedCount={snap.claimedCount}
        self={snap.self}
        onRename={handleRename}
      />

      <ActivityPill activity={snap.lastActivity} />

      <InspectorPill
        store={store}
        blockId={activeInspectorBlockId}
        cooldownUntilMs={snap.cooldownUntilMs}
        feedback={snap.lastFeedback}
      />

      <BoardControls
        zoomPercent={zoomPercent}
        onZoomIn={() => canvasRef.current?.zoomIn()}
        onZoomOut={() => canvasRef.current?.zoomOut()}
        onFit={() => canvasRef.current?.resetView()}
      />

      <div className="sr-only" aria-live="polite" aria-atomic="true">
        {snap.lastFeedback ? snap.lastFeedback.text : ""}
      </div>
    </div>
  );
}

export default App;
