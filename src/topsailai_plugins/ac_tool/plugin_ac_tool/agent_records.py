"""In-memory agent record management for ac_tool.

This module provides thread-safe in-memory storage for agent lifecycle records.
Records are created when a start command succeeds and cleared when a stop command
confirms the agent has exited. No disk persistence — records live only in the
process memory and are lost when the process exits.
"""

from __future__ import annotations

import json
import threading
import time
from dataclasses import dataclass, field
from typing import Any


@dataclass
class AgentRecord:
    """One agent lifecycle record.

    Attributes:
        session_id: Provider session ID (best-effort extracted from provider_response).
        resource_id: Cluster resource ID (res_xxx format).
        task: Task text that was sent to the agent.
        endpoint: Endpoint ID where the agent runs.
        project_workspace: Project workspace path.
        command_id: Command ID from the start receipt.
        started_at_ms: Unix timestamp in milliseconds when the agent was started.
        status: Current status ("running", "stopping", "stopped").
    """

    session_id: str | None
    resource_id: str | None
    task: str
    endpoint: str | None
    project_workspace: str | None
    command_id: str | None
    started_at_ms: int
    status: str = "running"


class AgentRecordStore:
    """Thread-safe in-memory store for agent records.

    This store is process-local and not persisted to disk. Records are keyed by
    resource_id (preferred) or session_id (fallback). The store is designed to be
    used as a module-level singleton.
    """

    def __init__(self) -> None:
        """Initialize an empty store with a reentrant lock for thread safety."""
        self._lock = threading.RLock()
        self._records: dict[str, AgentRecord] = {}

    def record_start(
        self,
        *,
        session_id: str | None,
        resource_id: str | None,
        task: str,
        endpoint: str | None,
        project_workspace: str | None,
        command_id: str | None,
    ) -> AgentRecord:
        """Record a successfully started agent.

        Args:
            session_id: Provider session ID (may be None if not extractable).
            resource_id: Cluster resource ID (preferred key).
            task: Task text sent to the agent.
            endpoint: Endpoint ID.
            project_workspace: Project workspace path.
            command_id: Command ID from the start receipt.

        Returns:
            The created AgentRecord.
        """
        record = AgentRecord(
            session_id=session_id,
            resource_id=resource_id,
            task=task,
            endpoint=endpoint,
            project_workspace=project_workspace,
            command_id=command_id,
            started_at_ms=int(time.time() * 1000),
            status="running",
        )
        key = self._key_for(record)
        with self._lock:
            self._records[key] = record
        return record

    def clear_on_stop(
        self,
        *,
        resource_id: str | None = None,
        session_id: str | None = None,
    ) -> bool:
        """Clear a record after a successful stop with exit confirmation.

        Args:
            resource_id: Cluster resource ID (preferred).
            session_id: Provider session ID (fallback).

        Returns:
            True if a record was found and cleared, False otherwise.
        """
        key = None
        if resource_id:
            key = self._key_from_ids(resource_id, None)
        elif session_id:
            key = self._key_from_ids(None, session_id)

        if key is None:
            return False

        with self._lock:
            if key in self._records:
                del self._records[key]
                return True
            return False

    def list_records(self) -> list[AgentRecord]:
        """Return all records, sorted by started_at_ms descending.

        Returns:
            List of AgentRecord objects.
        """
        with self._lock:
            records = list(self._records.values())
        return sorted(records, key=lambda r: r.started_at_ms, reverse=True)

    def get_record(
        self,
        *,
        resource_id: str | None = None,
        session_id: str | None = None,
    ) -> AgentRecord | None:
        """Get a specific record by resource_id or session_id.

        Args:
            resource_id: Cluster resource ID (preferred).
            session_id: Provider session ID (fallback).

        Returns:
            The AgentRecord if found, None otherwise.
        """
        key = None
        if resource_id:
            key = self._key_from_ids(resource_id, None)
        elif session_id:
            key = self._key_from_ids(None, session_id)

        if key is None:
            return None

        with self._lock:
            return self._records.get(key)

    def clear_all(self) -> None:
        """Clear all records (for testing)."""
        with self._lock:
            self._records.clear()

    def _key_for(self, record: AgentRecord) -> str:
        """Compute the storage key for a record."""
        return self._key_from_ids(record.resource_id, record.session_id)

    def _key_from_ids(
        self,
        resource_id: str | None,
        session_id: str | None,
    ) -> str | None:
        """Compute a storage key from resource_id or session_id.

        Prefers resource_id; falls back to session_id. Returns None if both are absent.
        """
        if resource_id:
            return f"res:{resource_id}"
        if session_id:
            return f"session:{session_id}"
        return None


def extract_session_id_from_provider_response(provider_response: str | None) -> str | None:
    """Best-effort extraction of session_id from the opaque provider_response.

    The provider_response is an opaque bounded string from the CLI. For start
    commands, it typically contains a JSON object with session_id and resource_id.
    This function attempts to parse it and extract the session_id field.

    Args:
        provider_response: The opaque provider response string.

    Returns:
        The extracted session_id, or None if extraction fails.
    """
    if not provider_response:
        return None

    try:
        data = json.loads(provider_response)
        if isinstance(data, dict):
            session_id = data.get("session_id") or data.get("provider_session_id")
            if isinstance(session_id, str) and session_id:
                return session_id
    except (json.JSONDecodeError, TypeError, ValueError):
        pass

    return None


def extract_resource_id_from_provider_response(provider_response: str | None) -> str | None:
    """Best-effort extraction of resource_id from the opaque provider_response.

    Args:
        provider_response: The opaque provider response string.

    Returns:
        The extracted resource_id, or None if extraction fails.
    """
    if not provider_response:
        return None

    try:
        data = json.loads(provider_response)
        if isinstance(data, dict):
            resource_id = data.get("resource_id")
            if isinstance(resource_id, str) and resource_id:
                return resource_id
    except (json.JSONDecodeError, TypeError, ValueError):
        pass

    return None


# Module-level singleton store.
_store = AgentRecordStore()


def get_store() -> AgentRecordStore:
    """Return the module-level singleton store."""
    return _store