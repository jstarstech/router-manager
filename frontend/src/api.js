/**
 * Fetches a JSON response from the given URL, with an optional init object.
 * If the response is not OK, throws an error with the status and statusText.
 * @param {string} url The URL to fetch.
 * @param {object} [init] Optional init object to pass to fetch.
 * @returns {Promise<JSON>} A promise that resolves with the JSON response.
 */
export function fetchJSON(url, init = {}) {
  return fetch(url, init).then(async (r) => {
    let data;
    try {
      data = await r.json();
    } catch (e) {
      // Not JSON
    }

    if (!r.ok) {
      throw new Error(data?.message || `${r.status} ${r.statusText}`);
    }

    return data;
  });
}

export function fetchJSONOrError(url, init = {}) {
  return fetchJSON(url, init).catch((error) => ({
    status: "error",
    message: error.message,
  }));
}

export function makeIPStaticRequest() {
  return fetchJSON("/api/dhcp-make-static", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: "{}",
  });
}
