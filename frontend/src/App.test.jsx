import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { IPRuleTable, isHealthConnected } from "./App.jsx";

const RULE = { status: "ok", data: { ".id": "*1", table: "vpn_wg0" } };
const TABLES = {
  status: "ok",
  data: [{ name: "main" }, { name: "vpn_wg0" }, { name: "vpn_wg2" }],
};

function mockFetch(routes) {
  const fn = vi.fn(async (url, init = {}) => {
    const method = (init.method || "GET").toUpperCase();
    const handler = routes[`${method} ${url}`];
    if (!handler) throw new Error(`unexpected fetch ${method} ${url}`);
    const body = await handler(init);
    return { ok: true, json: async () => body };
  });
  vi.stubGlobal("fetch", fn);
  return fn;
}

function tableRoutes({ rule = RULE, tables = TABLES, post = () => ({ status: "ok" }) } = {}) {
  return {
    "GET /api/ip-rule": () => rule,
    "GET /api/ip-rule-tables": () => tables,
    "POST /api/ip-rule": post,
  };
}

async function flush() {
  await act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 0));
  });
}

async function renderTable(options) {
  const fetchMock = mockFetch(tableRoutes(options));
  render(<IPRuleTable isConnected={true} />);
  await flush();
  return fetchMock;
}

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("isHealthConnected", () => {
  it("is true only when the backend reports connected", () => {
    expect(isHealthConnected({ connected: true })).toBe(true);
    expect(isHealthConnected({ connected: false })).toBe(false);
    expect(isHealthConnected({ status: "error", message: "down" })).toBe(false);
    expect(isHealthConnected(undefined)).toBe(false);
  });
});

describe("IPRuleTable visibility", () => {
  it("shows the card when another table exists", async () => {
    await renderTable();

    expect(screen.getByText("Traffic Routing")).toBeTruthy();
    const select = screen.getByRole("combobox");
    expect(select.value).toBe("vpn_wg0");
    expect(select.options).toHaveLength(3);
  });

  it("shows the card when the only alternative is main", async () => {
    await renderTable({
      rule: { status: "ok", data: { ".id": "*1", table: "vpn_wg0" } },
      tables: { status: "ok", data: [{ name: "vpn_wg0" }, { name: "main" }] },
    });

    expect(screen.getByText("Traffic Routing")).toBeTruthy();
  });

  it("hides the card when the current table is the only one", async () => {
    await renderTable({
      tables: { status: "ok", data: [{ name: "vpn_wg0" }] },
    });

    expect(screen.queryByText("Traffic Routing")).toBeNull();
  });

  it("hides the card when the user has no routing rule", async () => {
    await renderTable({
      rule: { status: "ok", data: null },
    });

    expect(screen.queryByText("Traffic Routing")).toBeNull();
  });

  it("hides the card when the tables request fails", async () => {
    const fetchMock = mockFetch({
      "GET /api/ip-rule": () => RULE,
      "GET /api/ip-rule-tables": () => {
        throw new Error("network down");
      },
    });
    render(<IPRuleTable isConnected={true} />);
    await flush();

    expect(fetchMock).toHaveBeenCalled();
    expect(screen.queryByText("Traffic Routing")).toBeNull();
  });
});

describe("IPRuleTable changeTable", () => {
  it("posts the selected table and updates the select on success", async () => {
    const post = vi.fn(() => ({ status: "ok" }));
    const fetchMock = await renderTable({ post });

    const select = screen.getByRole("combobox");
    fireEvent.change(select, { target: { value: "main" } });
    await flush();

    const postCall = fetchMock.mock.calls.find(
      ([, init]) => (init?.method || "GET") === "POST",
    );
    expect(postCall).toBeTruthy();
    expect(JSON.parse(postCall[1].body)).toEqual({ table: "main", ".id": "*1" });
    expect(post).toHaveBeenCalled();
    expect(screen.getByRole("combobox").value).toBe("main");
  });

  it("alerts and resets the select when the API returns an error status", async () => {
    const alertSpy = vi.spyOn(window, "alert").mockImplementation(() => {});
    await renderTable({
      post: () => ({ status: "error", message: "routing denied" }),
    });

    const select = screen.getByRole("combobox");
    fireEvent.change(select, { target: { value: "main" } });
    await flush();

    expect(alertSpy).toHaveBeenCalledWith("routing denied");
    expect(screen.getByRole("combobox").value).toBe("vpn_wg0");
  });

  it("alerts and resets the select when the request throws", async () => {
    const alertSpy = vi.spyOn(window, "alert").mockImplementation(() => {});
    await renderTable({
      post: () => {
        throw new Error("network down");
      },
    });

    const select = screen.getByRole("combobox");
    fireEvent.change(select, { target: { value: "main" } });
    await flush();

    expect(alertSpy).toHaveBeenCalledWith("network down");
    expect(screen.getByRole("combobox").value).toBe("vpn_wg0");
  });
});
