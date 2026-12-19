/**
 * A small dot that indicates the status of something.
 * @param {{ ok: boolean }} Props
 * @param {boolean} ok If true, the dot is green; otherwise, it is red.
 */
export function StatusDot({ ok }) {
  const color = ok ? "#4ade80" : "#f87171";
  return (
    <span
      className="inline-block w-1.5 h-1.5 rounded-full mr-2.5"
      style={{
        backgroundColor: color,
        boxShadow: `0 0 8px ${color}`,
        animation: "var(--animate-pulse-slow)",
      }}
    />
  );
}

