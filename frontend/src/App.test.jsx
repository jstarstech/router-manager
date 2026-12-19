import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { makeIPStaticRequest } from "./api.js";
import { IPRuleTable } from "./components/IPRuleTable.jsx";
import { PortMapping } from "./components/PortMapping.jsx";
import { isHealthConnected } from "./utils.js";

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

describe("PortMapping", () => {
  function portMappingRoutes(extra = {}) {
    return {
      "GET /api/port-mapping": () => ({ status: "ok", data: [] }),
      ...extra,
    };
  }

  it("blocks an invalid external port before posting", async () => {
    const alertSpy = vi.spyOn(window, "alert").mockImplementation(() => {});
    const fetchMock = mockFetch(portMappingRoutes());
    render(<PortMapping isConnected={true} />);
    await flush();

    fireEvent.change(screen.getByPlaceholderText("8080"), {
      target: { value: "70000" },
    });
    fireEvent.change(screen.getByPlaceholderText("80"), {
      target: { value: "80" },
    });
    fireEvent.submit(
      screen.getByRole("button", { name: "Add" }).closest("form"),
    );
    await flush();

    expect(alertSpy).toHaveBeenCalledWith(
      "External Port must be a valid number between 1 and 65535.",
    );
    const posts = fetchMock.mock.calls.filter(
      ([, init]) => (init?.method || "GET") === "POST",
    );
    expect(posts).toHaveLength(0);
  });

  it("posts a valid mapping with a JSON content type", async () => {
    const fetchMock = mockFetch(
      portMappingRoutes({
        "POST /api/port-mapping": () => ({ status: "ok" }),
      }),
    );
    render(<PortMapping isConnected={true} />);
    await flush();

    fireEvent.change(screen.getByPlaceholderText("8080"), {
      target: { value: "8080" },
    });
    fireEvent.change(screen.getByPlaceholderText("80"), {
      target: { value: "80" },
    });
    fireEvent.submit(
      screen.getByRole("button", { name: "Add" }).closest("form"),
    );
    await flush();

    const postCall = fetchMock.mock.calls.find(
      ([, init]) => (init?.method || "GET") === "POST",
    );
    expect(postCall).toBeTruthy();
    expect(postCall[1].headers["Content-Type"]).toBe("application/json");
    expect(JSON.parse(postCall[1].body)).toEqual({
      protocol: "tcp",
      externalPort: "8080",
      internalPort: "80",
      comment: "",
    });
  });

  it("refreshes mappings every 5 seconds", async () => {
    vi.useFakeTimers();
    try {
      let gets = 0;
      mockFetch({
        "GET /api/port-mapping": () => {
          gets++;
          return { status: "ok", data: [] };
        },
      });
      render(<PortMapping isConnected={true} />);
      await act(async () => {
        await vi.advanceTimersByTimeAsync(0);
      });
      expect(gets).toBe(1);

      await act(async () => {
        await vi.advanceTimersByTimeAsync(5000);
      });
      expect(gets).toBe(2);
    } finally {
      vi.useRealTimers();
    }
  });
});

describe("makeIPStaticRequest", () => {
  it("sends a JSON POST with an empty object", async () => {
    const fetchMock = vi.fn(async () => ({
      ok: true,
      json: async () => ({ status: "ok" }),
    }));
    vi.stubGlobal("fetch", fetchMock);

    const result = await makeIPStaticRequest();

    expect(result).toEqual({ status: "ok" });
    const [url, init] = fetchMock.mock.calls[0];
    expect(url).toBe("/api/dhcp-make-static");
    expect(init.method).toBe("POST");
    expect(init.headers["Content-Type"]).toBe("application/json");
    expect(init.body).toBe("{}");
  });
});
