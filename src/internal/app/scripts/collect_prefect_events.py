"""Dump recent Prefect events as JSON for the troubleshooting bundle.

The Prefect CLI has no non-streaming events command, so this script queries
the server's events API directly. It runs inside a task-worker (or the
task-manager itself where no worker is deployed); both ship httpx as a Prefect
dependency. The events endpoint caps the page size at 50, so recent events are
gathered by following next_page links.

The API URL is the one the container is configured with: PREFECT_API_URL when
the container sets it, otherwise the URL in Prefect's own settings, which
Infrahub 1.13 and later derive from the Infrahub workflow settings when Prefect
is imported. The local server is the last resort, for a task-manager container
that sets neither.
"""

import json
import os
import sys

import httpx

DEFAULT_API_URL = "http://localhost:4200/api"
PAGE_SIZE = 50
EVENT_LIMIT = 200
# Hard cap on pages followed. With PAGE_SIZE=50 and EVENT_LIMIT=200 four pages
# suffice; the bound stops a runaway loop if the API keeps returning a truthy
# next_page (FIX-9).
MAX_PAGES = 20


def configured_api_url() -> str:
    """Return the URL of the Prefect API that this container is configured to use."""
    from_environment = os.environ.get("PREFECT_API_URL")
    if from_environment:
        return from_environment
    try:
        from prefect.settings import get_current_settings

        from_settings = get_current_settings().api.url
    except Exception:
        # A Prefect release without these settings only reads the variable, which is not set here.
        from_settings = None
    return str(from_settings) if from_settings else DEFAULT_API_URL


def main() -> int:
    api_url = configured_api_url().rstrip("/")

    events = []
    total = 0
    with httpx.Client(timeout=30) as client:
        response = client.post(
            f"{api_url}/events/filter",
            json={"limit": PAGE_SIZE},
        )
        response.raise_for_status()
        page = response.json()
        total = page.get("total", 0)
        events.extend(page.get("events", []))

        pages = 1
        while len(events) < EVENT_LIMIT and page.get("next_page") and pages < MAX_PAGES:
            response = client.get(page["next_page"])
            response.raise_for_status()
            page = response.json()
            new_events = page.get("events", [])
            # A truthy next_page pointing at an empty page would otherwise spin
            # forever; stop as soon as a page yields nothing (FIX-9).
            if not new_events:
                break
            events.extend(new_events)
            pages += 1

    json.dump(
        {"total": total, "collected": len(events), "events": events[:EVENT_LIMIT]},
        sys.stdout,
        indent=2,
        default=str,
    )
    sys.stdout.write("\n")
    return 0


if __name__ == "__main__":
    sys.exit(main())
