#!/usr/bin/env python3
"""Discover and call the local phone_status tool over MCP Streamable HTTP."""

import argparse
import getpass
import json
import os
import sys
from urllib.error import HTTPError, URLError
from urllib.parse import urlsplit
from urllib.request import HTTPRedirectHandler, ProxyHandler, Request, build_opener


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def fetch_status(url, token):
    target = urlsplit(url)
    if target.scheme != "http" or target.hostname not in {"127.0.0.1", "localhost", "::1"}:
        raise ValueError("Use an HTTP loopback URL for this development credential.")
    opener = build_opener(ProxyHandler({}), NoRedirect())
    headers = {
        "Accept": "application/json, text/event-stream",
        "Content-Type": "application/json",
        "Authorization": f"Bearer {token}",
    }

    def rpc(method, request_id=None, params=None):
        message = {"jsonrpc": "2.0", "method": method}
        if request_id is not None:
            message["id"] = request_id
        if params is not None:
            message["params"] = params
        request = Request(url, json.dumps(message).encode(), headers=headers)
        with opener.open(request, timeout=8) as response:
            if session := response.headers.get("Mcp-Session-Id"):
                headers["Mcp-Session-Id"] = session
            if request_id is None:
                return None
            payload = json.load(response)
        if error := payload.get("error"):
            raise RuntimeError(error.get("message", "MCP call failed."))
        if payload.get("id") != request_id:
            raise RuntimeError(f"MCP response ID did not match {method}.")
        return payload["result"]

    initialized = rpc("initialize", 1, {
        "protocolVersion": "2025-11-25",
        "capabilities": {},
        "clientInfo": {"name": "phone-status-smoke", "version": "1"},
    })
    headers["MCP-Protocol-Version"] = initialized["protocolVersion"]
    rpc("notifications/initialized")
    catalog = rpc("tools/list", 2)
    if not any(tool["name"] == "phone_status" for tool in catalog["tools"]):
        raise RuntimeError("phone_status was not advertised by the server.")
    result = rpc("tools/call", 3, {"name": "phone_status", "arguments": {}})
    if result.get("isError"):
        raise RuntimeError(result["content"][0]["text"])
    status = result["structuredContent"]
    if status.get("platform") != "android" or not status.get("gateway_running"):
        raise RuntimeError("The tool did not return a running Android service.")
    return status


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--url", default="http://127.0.0.1:18790/mcp")
    args = parser.parse_args()
    token = os.environ.get("ANDROID_MCP_LOCAL_TOKEN") or getpass.getpass("Local gateway token: ")
    try:
        status = fetch_status(args.url, token)
    except (HTTPError, URLError, RuntimeError, TimeoutError, ValueError, KeyError) as error:
        print(f"phone_status failed: {error}", file=sys.stderr)
        return 1
    print(json.dumps(status, indent=2, sort_keys=True))
    return 0


if __name__ == "__main__":
    sys.exit(main())
