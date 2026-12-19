import { use } from "react";
import { CopyableIP } from "./CopyableIP.jsx";
import { DataCard } from "./DataCard.jsx";
import { StatusDot } from "./StatusDot.jsx";
import { formatDurationToDaysTime } from "../utils.js";

export function HealthStatusBar({
  promise,
  ipInfoPromise,
  makeIPStatic = () => {},
  isConnected,
}) {
  const response = use(promise);
  const ipInfoResponse = use(ipInfoPromise);
  const isOk = response?.status === "ok";
  const data = response.data?.info || {};
  const userIP = response.data?.["user-ip"] || "unknown";
  const lease = ipInfoResponse?.data?.lease || {};

  return (
    <div className="grid grid-cols-1 md:grid-cols-2 gap-4 mb-8">
      <DataCard title="System Identity">
        {isOk ? (
          <>
            <p className="text-paper/80">
              {data.platform} {data["board-name"]}
            </p>
            <p
              className="text-[10px]"
              style={{
                color:
                  "color-mix(in srgb, var(--color-paper) 40%, transparent)",
              }}
            >
              Arch: {data["architecture-name"]} · Soft: {data.version}
            </p>
            <p className="pt-2 flex items-center">
              <StatusDot ok={isOk && isConnected} />
              <span className="opacity-60 mr-1 text-[10px] uppercase">
                Uptime:
              </span>
              <span className="text-rust">
                {formatDurationToDaysTime(data.uptime)}
              </span>
            </p>
          </>
        ) : (
          <p className="text-rust italic text-[10px]">
            System identity unreachable
          </p>
        )}
      </DataCard>

      <DataCard title="Client Connection">
        <div className="space-y-2">
          <div className="flex items-center">
            <StatusDot ok={isConnected} />
            <span className="opacity-60 mr-1 text-[10px] uppercase">IP:</span>
            <CopyableIP ip={userIP} />
          </div>

          {ipInfoResponse?.status === "ok" ? (
            <>
              {ipInfoResponse.data?.["bridge-port"] && (
                <p className="flex items-center">
                  <StatusDot ok={isConnected} />
                  <span className="opacity-60 mr-1 text-[10px] uppercase">
                    Port:
                  </span>
                  <span className="text-rust font-bold">
                    {ipInfoResponse.data?.["bridge-port"]}
                  </span>
                </p>
              )}
              <div className="pt-2 flex items-center justify-between border-t border-paper/5 mt-2 pt-3">
                <p className="flex items-center">
                  <StatusDot ok={lease["dynamic"] === "false" && isConnected} />
                  <span className="opacity-60 mr-1 text-[10px] uppercase">
                    Lease:
                  </span>
                  <span
                    className={
                      lease["dynamic"] === "false" ? "text-sage" : "text-gold"
                    }
                  >
                    {lease["dynamic"] === "false" ? "Static" : "Dynamic"}
                  </span>
                </p>
                {lease["dynamic"] !== "false" && (
                  <button
                    onClick={makeIPStatic}
                    disabled={!isConnected}
                    className="btn-etched disabled:opacity-30 disabled:cursor-not-allowed"
                  >
                    Fix IP
                  </button>
                )}
              </div>
            </>
          ) : (
            <div className="pt-2 border-t border-paper/5 mt-2 pt-3">
              {ipInfoResponse?.status === "error" &&
              ipInfoResponse?.message === "ip not found" ? (
                <p className="flex items-center text-rust/80 italic text-[10px]">
                  <StatusDot ok={false} /> No DHCP lease for {userIP}
                </p>
              ) : (
                <p className="flex items-center text-rust italic text-[10px]">
                  <StatusDot ok={false} /> IP info pending...
                </p>
              )}
            </div>
          )}
        </div>
      </DataCard>
    </div>
  );
}

