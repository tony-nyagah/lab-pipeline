"""Sample intake: reception registers samples, which are stored and queued for analysis."""
import json
import os
import secrets
import socket
from datetime import datetime, timezone
from typing import Literal

import psycopg
import redis.asyncio as redis
from fastapi import FastAPI, Form, HTTPException, Request
from fastapi.responses import PlainTextResponse, RedirectResponse
from fastapi.templating import Jinja2Templates
from pydantic import BaseModel, Field

DB_DSN = (
    f"host={os.environ.get('DB_HOST', 'postgres')} "
    f"dbname={os.environ.get('DB_NAME', 'lab')} "
    f"user={os.environ.get('DB_USER', 'lab')} "
    f"password={os.environ.get('DB_PASSWORD', 'lab')}"
)
QUEUE = os.environ.get("QUEUE_NAME", "assay-queue")
queue = redis.Redis(host=os.environ.get("REDIS_HOST", "redis"), socket_timeout=2)

SampleType = Literal["water", "soil", "blood", "serum"]
Assay = Literal["ph", "conductivity", "heavy_metals", "glucose"]
ASSAY_NAMES = {
    "ph": "pH",
    "conductivity": "Conductivity",
    "heavy_metals": "Heavy metals panel (Pb, Cd, As)",
    "glucose": "Glucose",
}
POD = socket.gethostname()  # in Kubernetes this is the pod name

app = FastAPI(title="Sample Intake")
templates = Jinja2Templates(directory=os.path.join(os.path.dirname(__file__), "templates"))


async def register(sample_type: str, assay: str) -> str:
    code = f"S-{datetime.now(timezone.utc):%y%m%d}-{secrets.token_hex(3).upper()}"
    async with await psycopg.AsyncConnection.connect(DB_DSN, connect_timeout=3) as conn:
        cur = await conn.execute(
            "INSERT INTO samples (sample_code, sample_type, assay) VALUES (%s, %s, %s) RETURNING id",
            (code, sample_type, assay),
        )
        (sample_id,) = await cur.fetchone()
    await queue.lpush(QUEUE, json.dumps({"id": sample_id, "sample_code": code, "assay": assay}))
    return code


@app.get("/", include_in_schema=False)
async def index(request: Request, registered: str | None = None):
    return templates.TemplateResponse(
        request,
        "index.html",
        {
            "sample_types": SampleType.__args__,
            "assays": ASSAY_NAMES,
            "registered": registered,
            "pod": POD,
        },
    )


@app.post("/samples", include_in_schema=False)
async def submit_form(sample_type: SampleType = Form(), assay: Assay = Form()):
    code = await register(sample_type, assay)
    return RedirectResponse(f"/?registered={code}", status_code=303)


class SampleBatch(BaseModel):
    sample_type: SampleType
    assay: Assay
    count: int = Field(1, ge=1, le=100)


class Registered(BaseModel):
    registered: list[str]
    pod: str


@app.post("/api/samples", status_code=201, response_model=Registered)
async def submit_api(batch: SampleBatch):
    """Register one or more samples. Handy for scripts and load tests."""
    codes = [await register(batch.sample_type, batch.assay) for _ in range(batch.count)]
    return Registered(registered=codes, pod=POD)


@app.get("/healthz", response_class=PlainTextResponse, include_in_schema=False)
async def healthz():
    # Liveness: is the process alive? Deliberately does NOT check dependencies,
    # otherwise a database outage would make Kubernetes restart every intake pod.
    return "ok"


@app.get("/readyz", response_class=PlainTextResponse, include_in_schema=False)
async def readyz():
    # Readiness: can this pod do useful work right now? If not, Kubernetes
    # stops sending it traffic (but doesn't restart it).
    try:
        async with await psycopg.AsyncConnection.connect(DB_DSN, connect_timeout=2) as conn:
            await conn.execute("SELECT 1")
        await queue.ping()
    except Exception as e:  # noqa: BLE001
        raise HTTPException(503, f"not ready: {e}")
    return "ready"
