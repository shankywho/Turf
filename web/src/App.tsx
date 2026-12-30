import { useEffect, useState } from "react";

type BackendState = "connecting" | "ready" | "offline";

const STATUS_LABELS: Record<BackendState, string> = {
  connecting: "Connecting",
  ready: "Backend Ready",
  offline: "Offline",
};

const API_BASE_URL = (import.meta.env.VITE_API_URL || "http://localhost:8080").replace(/\/+$/, "");

export function App() {
  const [status, setStatus] = useState<BackendState>("connecting");

  useEffect(() => {
    const controller = new AbortController();

    async function checkHealth() {
      try {
        const res = await fetch(`${API_BASE_URL}/healthz`, {
          method: "GET",
          signal: controller.signal,
        });
        if (!res.ok) {
          setStatus("offline");
          return;
        }
        const data = (await res.json()) as { status?: string };
        setStatus(data.status === "ok" ? "ready" : "offline");
      } catch {
        if (!controller.signal.aborted) {
          setStatus("offline");
        }
      }
    }

    void checkHealth();
    return () => controller.abort();
  }, []);

  return (
    <div className="app-shell">
      <header className="top-bar">
        <h1 className="wordmark">Turf</h1>
        <span className="status-badge" role="status" aria-live="polite">
          <span className="status-dot" data-state={status} aria-hidden="true" />
          {STATUS_LABELS[status]}
        </span>
      </header>
      <main className="placeholder-main">
        <span>40×25 shared board shell — Phase 1 foundation ready.</span>
      </main>
    </div>
  );
}

export default App;
