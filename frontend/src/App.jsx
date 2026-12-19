import { Suspense, use, useEffect, useState, useTransition } from "react";
import { fetchJSONOrError, makeIPStaticRequest } from "./api.js";
import { HealthStatusBar } from "./components/HealthStatusBar.jsx";
import { IPRuleTable } from "./components/IPRuleTable.jsx";
import { LoadingFallback } from "./components/LoadingFallback.jsx";
import { PortMapping } from "./components/PortMapping.jsx";
import { isHealthConnected } from "./utils.js";

export default function App() {
  // React 19: store promises directly in state — use() unwraps in Suspense
  const [healthPromise, setHealthPromise] = useState(() =>
    fetchJSONOrError("/api/health"),
  );
  const [ipInfoPromise, setIpInfoPromise] = useState(() =>
    fetchJSONOrError("/api/ip-info"),
  );
  const [isPending, startTransition] = useTransition();

  return (
    <Suspense fallback={<LoadingFallback />}>
      <AppContent
        healthPromise={healthPromise}
        setHealthPromise={setHealthPromise}
        ipInfoPromise={ipInfoPromise}
        setIpInfoPromise={setIpInfoPromise}
        isPending={isPending}
        startTransition={startTransition}
      />
    </Suspense>
  );
}

function AppContent({
  healthPromise,
  setHealthPromise,
  ipInfoPromise,
  setIpInfoPromise,
  isPending,
  startTransition,
}) {
  const healthResponse = use(healthPromise);
  const version = healthResponse?.version || "dev";
  const isConnected = isHealthConnected(healthResponse);

  useEffect(() => {
    let isCancelled = false;
    let timer;
    let timeout;
    let controller;

    async function poll() {
      if (isCancelled) return;

      controller = new AbortController();
      timeout = setTimeout(() => controller.abort(), 5000);
      const nextPromise = fetchJSONOrError("/api/health", {
        signal: controller.signal,
      });

      startTransition(() => {
        setHealthPromise(nextPromise);
      });

      await nextPromise;
      clearTimeout(timeout);
      timeout = undefined;
      controller = undefined;

      if (!isCancelled) {
        timer = setTimeout(poll, 5000);
      }
    }

    poll();

    return () => {
      isCancelled = true;
      clearTimeout(timer);
      clearTimeout(timeout);
      if (controller) controller.abort();
    };
  }, [setHealthPromise, startTransition]);

  const makeIPStatic = async () => {
    if (!isConnected) return;
    try {
      const response = await makeIPStaticRequest();

      if (response.status === "ok") {
        startTransition(() => {
          setIpInfoPromise(fetchJSONOrError("/api/ip-info"));
        });
      } else {
        alert("Failed to make IP address static " + response.message);
      }
    } catch (error) {
      alert("Error making IP address static: " + error.message);
    }
  };

  const fadeUp = (delay = 0) => ({
    animation: "var(--animate-fade-up)",
    animationDelay: `${delay}ms`,
    opacity: 0,
  });

  return (
    <div
      className="min-h-screen selection:bg-rust/30 transition-opacity duration-700"
      style={{
        background: "var(--color-ink)",
        color: "var(--color-paper)",
        opacity: isConnected ? 1 : 0.7,
      }}
    >
      <div
        className="fixed inset-0 pointer-events-none"
        style={{
          opacity: 0.02,
          backgroundImage:
            "url(\"data:image/svg+xml,%3Csvg viewBox='0 0 256 256' xmlns='http://www.w3.org/2000/svg'%3E%3Cfilter id='n'%3E%3CfeTurbulence type='fractalNoise' baseFrequency='0.9' numOctaves='4' stitchTiles='stitch'/%3E%3C/filter%3E%3Crect width='100%25' height='100%25' filter='url(%23n)'/%3E%3C/svg%3E\")",
        }}
      />

      <div
        className="fixed top-0 right-0 w-[800px] h-[800px] pointer-events-none"
        style={{
          background: `radial-gradient(circle at 80% 20%, color-mix(in srgb, var(${isConnected ? "--color-rust" : "--color-gold"}) 5%, transparent) 0%, transparent 70%)`,
        }}
      />

      <div className="relative max-w-4xl mx-auto px-6 py-12 md:py-24">
        <header className="mb-12" style={fadeUp(0)}>
          <div className="flex items-baseline justify-between mb-6">
            <h1
              className="text-3xl md:text-5xl leading-none tracking-tighter"
              style={{ fontFamily: "var(--font-display)" }}
            >
              Router{" "}
              <em style={{ color: "var(--color-rust)", fontStyle: "italic" }}>
                Manager
              </em>
            </h1>
            <div className="flex flex-col items-end gap-1">
              <div className="font-mono text-[10px] opacity-20 uppercase tracking-[0.2em]">
                {version}
              </div>
              {!isConnected && (
                <div className="font-mono text-[9px] text-gold uppercase tracking-widest animate-pulse">
                  Offline • Reconnecting
                </div>
              )}
            </div>
          </div>

          <p
            className="font-mono text-xs leading-relaxed max-w-md mb-8"
            style={{
              color: "color-mix(in srgb, var(--color-paper) 40%, transparent)",
            }}
          >
            Dashboard to manage network access, open ports, and routing preferences.
          </p>

          <HealthStatusBar
            promise={healthPromise}
            ipInfoPromise={ipInfoPromise}
            makeIPStatic={makeIPStatic}
            isConnected={isConnected}
          />
        </header>

        <section className="space-y-8" style={fadeUp(100)}>
          <IPRuleTable isConnected={isConnected} />
          <PortMapping isConnected={isConnected} />
        </section>

        <footer
          className="mt-24 pt-8 flex items-center justify-between"
          style={{
            borderTop:
              "1px solid color-mix(in srgb, var(--color-paper) 5%, transparent)",
          }}
        >
          <p
            className="font-mono text-[10px] uppercase tracking-widest"
            style={{
              color: "color-mix(in srgb, var(--color-paper) 20%, transparent)",
            }}
          >
            © 2026 Router Manager System
          </p>
          <div className="flex gap-4 opacity-20 hover:opacity-100 transition-opacity">
            <div className="w-1 h-1 rounded-full bg-paper" />
            <div className="w-1 h-1 rounded-full bg-paper" />
            <div className="w-1 h-1 rounded-full bg-paper" />
          </div>
        </footer>
      </div>
    </div>
  );
}
