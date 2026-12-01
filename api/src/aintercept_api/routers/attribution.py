from fastapi import APIRouter, Query, Request
from pydantic import AwareDatetime

from aintercept_api import claude_code as cc
from aintercept_api import pages, ranges
from aintercept_api.models.attribution import AttributionResponse, CredentialType, Provider, Reason
from aintercept_api.models.common import Meta
from aintercept_api.routers.people import FROM, TO
from aintercept_api.timeutil import ns_to_dt

router = APIRouter()
REASON = Query(None, description="Only the credentials without a person for this reason.")
PROVIDER = Query(None, description="Only this provider's credentials.")
TYPE = Query(None, description="Only credentials of this type.")


@router.get("/attribution", response_model=AttributionResponse)
def get_attribution(
    request: Request,
    from_: AwareDatetime | None = FROM,
    to: AwareDatetime | None = TO,
    reason: Reason | None = REASON,
    provider: Provider | None = PROVIDER,
    type: CredentialType | None = TYPE,  # noqa: A002 (the contract's name)
    q: str | None = Query(None, description="Substring of the key hint or the client (case-insensitive)."),
    sort: str = Query("modelCalls", pattern="^(modelCalls|firstSeen|lastSeen)$"),
    order: str = Query("desc", pattern="^(asc|desc)$"),
    page: int = Query(1, ge=1),
    pageSize: int = Query(20, ge=1, le=200),  # noqa: N803
) -> AttributionResponse:
    """Who is behind each model call (handoff §11U): the share attributed to a person, by provider and credential
    type and over time, and the credentials without a person. The filters, sort and page apply to the
    credentials' list; the counts are the range's."""
    now_dt = request.app.state.clock()
    lo, hi = ranges.given(from_, to)
    configured: frozenset[str] = getattr(request.app.state, "directories", frozenset())
    with pages.read(request, "attribution") as reader:
        data, newest = reader.attribution(
            cc.to_ns(now_dt), lo, hi, configured, reason, provider, type, q, sort, order, page, pageSize
        )
    meta = Meta(
        asOf=now_dt,
        lastDataAt=ns_to_dt(newest),
        from_=ns_to_dt(lo),
        to=ns_to_dt(hi),
        page=page,
        pageSize=pageSize,
        total=data.unresolved.total,
    )
    return AttributionResponse(data=data, meta=meta)
