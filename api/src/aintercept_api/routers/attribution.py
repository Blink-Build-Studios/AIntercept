from fastapi import APIRouter, HTTPException, Query, Request
from pydantic import AwareDatetime

from aintercept_api import claude_code as cc
from aintercept_api import pages, ranges
from aintercept_api.models.attribution import (
    AttributionResponse,
    CredentialDetailResponse,
    CredentialType,
    Provider,
    Reason,
)
from aintercept_api.models.common import ErrorResponse, Meta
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
    page: int = Query(1, ge=1),
    pageSize: int = Query(20, ge=1, le=200),  # noqa: N803
) -> AttributionResponse:
    """Who is behind each model call (handoff §11U, §11V): the share attributed to a person, by provider and
    credential type and over time, and the credentials without a person, in a fixed order (most model calls first,
    then the latest seen; no sort). The filters and page apply to the credentials' list; the counts are the
    range's."""
    now_dt = request.app.state.clock()
    lo, hi = ranges.given(from_, to)
    configured: frozenset[str] = getattr(request.app.state, "directories", frozenset())
    with pages.read(request, "attribution") as reader:
        data, newest = reader.attribution(
            cc.to_ns(now_dt), lo, hi, configured, reason, provider, type, q, page, pageSize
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


@router.get(
    "/attribution/credentials/{credentialId}",
    response_model=CredentialDetailResponse,
    responses={404: {"model": ErrorResponse, "description": "No credential without a person in the range"}},
)
def get_attribution_credential(
    request: Request,
    credentialId: str,  # noqa: N803 (the contract's camelCase path parameter)
    from_: AwareDatetime | None = FROM,
    to: AwareDatetime | None = TO,
) -> CredentialDetailResponse:
    """The credential drawer (handoff §11V, endpoint #20): the list's row for one credential (`none` for the calls
    with no credential), its calls by UTC day over the range, and its latest five lookups. A 404 for one that isn't
    in the list: no model calls in the range, or a person."""
    now_dt = request.app.state.clock()
    lo, hi = ranges.given(from_, to)
    with pages.read(request, "attribution/credential") as reader:
        detail = reader.attribution_credential(cc.to_ns(now_dt), lo, hi, credentialId)
    if detail is None:
        raise HTTPException(status_code=404, detail=f"No credential without a person {credentialId} in the range")
    meta = Meta(asOf=now_dt, lastDataAt=detail.lastSeen, from_=ns_to_dt(lo), to=ns_to_dt(hi))
    return CredentialDetailResponse(data=detail, meta=meta)
