import { useEffect, useState } from "react";
import { fetchJSON, fetchJSONOrError } from "../api.js";
import { DataCard } from "./DataCard.jsx";

export function IPRuleTable({ isConnected }) {
  const [resRule, setRes] = useState(null);
  const [resTables, setTables] = useState(null);
  const [selectedTable, setSelectedTable] = useState("");

  const tables = resTables?.data || [];

  useEffect(() => {
    let isCancelled = false;
    let timer;

    async function poll() {
      if (isCancelled) return;
      const [_resRule, _resTables] = await Promise.all([
        fetchJSONOrError("/api/ip-rule"),
        fetchJSONOrError("/api/ip-rule-tables"),
      ]);
      if (isCancelled) return;

      setRes(_resRule);
      setSelectedTable(_resRule.data?.table || "");
      setTables(_resTables);

      timer = setTimeout(poll, 5000);
    }

    poll();

    return () => {
      isCancelled = true;
      clearTimeout(timer);
    };
  }, []);

  const changeTable = async (e) => {
    if (!isConnected) return;
    const value = e.target.value;

    try {
      const res = await fetchJSON("/api/ip-rule", {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
        },
        body: JSON.stringify({ table: value, ".id": resRule?.data?.[".id"] }),
      });

      if (res.status === "ok") {
        setSelectedTable(value);
        return;
      }
      alert(res.message || "Failed to change the routing table");
    } catch (error) {
      alert(error.message);
    }

    e.target.value = resRule?.data?.table || "";
  };

  const currentTable = resRule?.data?.table;
  const hasAlternativeTable = tables.some(
    (table) => table.name !== currentTable,
  );

  if (resRule?.status === "ok" && currentTable && hasAlternativeTable) {
    return (
      <section className="fade-up" style={{ animationDelay: "100ms" }}>
        <DataCard title="Traffic Routing">
          <div
            className={`flex flex-col sm:flex-row sm:items-center justify-between gap-4 transition-opacity ${isConnected ? "opacity-100" : "opacity-50"}`}
          >
            <div className="space-y-1">
              <p className="text-paper/90 font-bold">Active Routing Rule</p>
              <p className="text-[10px] text-paper/40 leading-tight">
                Traffic from your IP is currently being processed by the table
                selected below.
              </p>
            </div>
            <div className="relative group self-start sm:self-auto w-full sm:w-auto">
              <select
                className="appearance-none w-full bg-ink text-rust border border-rust/20 hover:border-rust/40 active:border-rust focus:border-rust outline-none rounded px-4 py-2 text-sm font-mono transition-all pr-10 cursor-pointer disabled:cursor-not-allowed"
                value={selectedTable}
                onChange={changeTable}
                disabled={!isConnected}
              >
                {tables.map((table) => (
                  <option key={table["name"]} value={table["name"]}>
                    {table.name}
                  </option>
                ))}
              </select>
              <div className="absolute right-3 top-1/2 -translate-y-1/2 pointer-events-none opacity-40 group-hover:opacity-100 transition-opacity">
                <svg
                  width="12"
                  height="12"
                  viewBox="0 0 12 12"
                  fill="none"
                  xmlns="http://www.w3.org/2000/svg"
                >
                  <path
                    d="M3 4.5L6 7.5L9 4.5"
                    stroke="currentColor"
                    strokeWidth="1.5"
                    strokeLinecap="round"
                    strokeLinejoin="round"
                  />
                </svg>
              </div>
            </div>
          </div>
        </DataCard>
      </section>
    );
  }

  return <></>;
}

