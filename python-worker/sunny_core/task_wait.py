"""Cooperative waits for worker tasks; in-flight I/O keeps its own timeout."""
from __future__ import annotations

import time
from typing import Callable, TypeVar

T = TypeVar("T")


def sleep_with_cancel(seconds: float, check_cancelled: Callable[[], None]) -> None:
    deadline = time.monotonic() + max(0.0, seconds)
    while True:
        check_cancelled()
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            return
        time.sleep(min(0.25, remaining))


def wait_for_result(
    poll: Callable[[float], T],
    *,
    timeout: float,
    check_cancelled: Callable[[], None],
    timeout_message: str,
) -> T:
    """Pass a bounded budget to each poll and observe cancellation on return."""
    deadline = time.monotonic() + max(0.0, timeout)
    last_timeout = None
    while True:
        check_cancelled()
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            raise TimeoutError(timeout_message) from last_timeout
        try:
            result = poll(min(10.0, remaining))
        except TimeoutError as exc:
            last_timeout = exc
        else:
            check_cancelled()
            # Readers may finish an in-flight network call after their budget.
            # Preserve an already received code rather than consume and discard it.
            return result
        # Some custom readers return a timeout immediately. Avoid a busy loop.
        sleep_with_cancel(min(0.25, max(0.0, deadline - time.monotonic())), check_cancelled)
