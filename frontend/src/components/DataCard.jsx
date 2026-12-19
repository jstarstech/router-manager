export function DataCard({ title, children, icon }) {
  return (
    <div className="glass-card p-4 flex flex-col gap-3">
      <header className="flex items-center justify-between">
        <span
          className="font-mono text-[10px] uppercase tracking-widest"
          style={{
            color: "color-mix(in srgb, var(--color-paper) 30%, transparent)",
          }}
        >
          {title}
        </span>
        {icon && <span className="opacity-20">{icon}</span>}
      </header>
      <div className="font-mono text-xs space-y-2">{children}</div>
    </div>
  );
}

