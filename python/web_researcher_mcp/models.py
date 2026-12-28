"""
web_researcher_mcp.models
~~~~~~~~~~~~~~~~~~~~~~~~~
Dataclasses for web-researcher-mcp tool responses.

AUTO-GENERATED — do not edit by hand.
Run: make gen-python-client
"""
from __future__ import annotations

from dataclasses import dataclass, field
from typing import Any, Optional


class MCPError(Exception):
    """Raised when a tool call returns isError: true or a JSON-RPC error."""

    def __init__(self, message: str, code: str | None = None) -> None:
        super().__init__(message)
        self.message = message
        self.code = code


@dataclass
class AcademicSearchPaper:
    abstract: Optional[str] = None
    authors: list[str] = field(default_factory=list)
    citationCount: Optional[int] = None
    citationIntents: list[str] = field(default_factory=list)
    doi: Optional[str] = None
    fullText: Optional[str] = None
    isInDoaj: Optional[bool] = None
    isInfluential: Optional[bool] = None
    journal: Optional[str] = None
    lowConfidenceDomain: Optional[bool] = None
    openAccess: Optional[bool] = None
    pdfUrl: Optional[str] = None
    source: Optional[str] = None
    title: Optional[str] = None
    tldr: Optional[str] = None
    url: Optional[str] = None
    year: Optional[int] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "AcademicSearchPaper | None":
        if d is None:
            return None
        return cls(
            abstract=d.get('abstract'),
            authors=list(d.get('authors') or []),
            citationCount=d.get('citationCount'),
            citationIntents=list(d.get('citationIntents') or []),
            doi=d.get('doi'),
            fullText=d.get('fullText'),
            isInDoaj=d.get('isInDoaj'),
            isInfluential=d.get('isInfluential'),
            journal=d.get('journal'),
            lowConfidenceDomain=d.get('lowConfidenceDomain'),
            openAccess=d.get('openAccess'),
            pdfUrl=d.get('pdfUrl'),
            source=d.get('source'),
            title=d.get('title'),
            tldr=d.get('tldr'),
            url=d.get('url'),
            year=d.get('year'),
        )

@dataclass
class AcademicSearchResponse:
    hints: dict[str, Any] = field(default_factory=dict)
    papers: list[AcademicSearchPaper] = field(default_factory=list)
    query: Optional[str] = None
    resultCount: Optional[int] = None
    source: Optional[str] = None
    totalResults: Optional[int] = None
    trust: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "AcademicSearchResponse | None":
        if d is None:
            return None
        return cls(
            hints=dict(d.get('hints') or {}),
            papers=[AcademicSearchPaper.from_dict(i) for i in (d.get('papers') or [])],
            query=d.get('query'),
            resultCount=d.get('resultCount'),
            source=d.get('source'),
            totalResults=d.get('totalResults'),
            trust=d.get('trust'),
        )

@dataclass
class Analytics:
    firstSeen: Optional[str] = None
    lastSeen: Optional[str] = None
    recentTools: list[str] = field(default_factory=list)
    tenantId: Optional[str] = None
    toolCounts: dict[str, Any] = field(default_factory=dict)
    totalCalls: Optional[int] = None
    userId: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "Analytics | None":
        if d is None:
            return None
        return cls(
            firstSeen=d.get('firstSeen'),
            lastSeen=d.get('lastSeen'),
            recentTools=list(d.get('recentTools') or []),
            tenantId=d.get('tenantId'),
            toolCounts=dict(d.get('toolCounts') or {}),
            totalCalls=d.get('totalCalls'),
            userId=d.get('userId'),
        )

@dataclass
class ArchiveSourceResponse:
    archivedAt: Optional[str] = None
    captured: Optional[bool] = None
    httpStatus: Optional[int] = None
    pollUrl: Optional[str] = None
    provenance: list[str] = field(default_factory=list)
    reason: Optional[str] = None
    requestedUrl: Optional[str] = None
    snapshotUrl: Optional[str] = None
    source: Optional[str] = None
    status: Optional[str] = None
    trust: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "ArchiveSourceResponse | None":
        if d is None:
            return None
        return cls(
            archivedAt=d.get('archivedAt'),
            captured=d.get('captured'),
            httpStatus=d.get('httpStatus'),
            pollUrl=d.get('pollUrl'),
            provenance=list(d.get('provenance') or []),
            reason=d.get('reason'),
            requestedUrl=d.get('requestedUrl'),
            snapshotUrl=d.get('snapshotUrl'),
            source=d.get('source'),
            status=d.get('status'),
            trust=d.get('trust'),
        )

@dataclass
class AuditBibliographyEntry:
    archivedUrl: Optional[str] = None
    claim: Optional[str] = None
    claimContentWords: Optional[int] = None
    claimEvidence: list[str] = field(default_factory=list)
    claimFetchError: Optional[str] = None
    claimSourceUrl: Optional[str] = None
    claimSparsityNote: Optional[str] = None
    claimSupport: Optional[str] = None
    contrastSignal: Optional[bool] = None
    doi: Optional[str] = None
    exists: Optional[bool] = None
    finalUrl: Optional[str] = None
    flags: list[str] = field(default_factory=list)
    httpStatus: Optional[int] = None
    index: Optional[int] = None
    linkFailure: Optional[str] = None
    linkLive: Optional[bool] = None
    linkOutcome: Optional[str] = None
    reason: Optional[str] = None
    retractionStatus: dict[str, Any] = field(default_factory=dict)
    title: Optional[str] = None
    url: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "AuditBibliographyEntry | None":
        if d is None:
            return None
        return cls(
            archivedUrl=d.get('archivedUrl'),
            claim=d.get('claim'),
            claimContentWords=d.get('claimContentWords'),
            claimEvidence=list(d.get('claimEvidence') or []),
            claimFetchError=d.get('claimFetchError'),
            claimSourceUrl=d.get('claimSourceUrl'),
            claimSparsityNote=d.get('claimSparsityNote'),
            claimSupport=d.get('claimSupport'),
            contrastSignal=d.get('contrastSignal'),
            doi=d.get('doi'),
            exists=d.get('exists'),
            finalUrl=d.get('finalUrl'),
            flags=list(d.get('flags') or []),
            httpStatus=d.get('httpStatus'),
            index=d.get('index'),
            linkFailure=d.get('linkFailure'),
            linkLive=d.get('linkLive'),
            linkOutcome=d.get('linkOutcome'),
            reason=d.get('reason'),
            retractionStatus=dict(d.get('retractionStatus') or {}),
            title=d.get('title'),
            url=d.get('url'),
        )

@dataclass
class AuditBibliographyResponse:
    checkedAt: Optional[str] = None
    entries: list[AuditBibliographyEntry] = field(default_factory=list)
    entryCount: Optional[int] = None
    skipped: Optional[int] = None
    skippedNote: Optional[str] = None
    source: Optional[str] = None
    summary: Optional[AuditBibliographySummary] = None
    trust: Optional[str] = None
    warning: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "AuditBibliographyResponse | None":
        if d is None:
            return None
        return cls(
            checkedAt=d.get('checkedAt'),
            entries=[AuditBibliographyEntry.from_dict(i) for i in (d.get('entries') or [])],
            entryCount=d.get('entryCount'),
            skipped=d.get('skipped'),
            skippedNote=d.get('skippedNote'),
            source=d.get('source'),
            summary=AuditBibliographySummary.from_dict(d.get('summary')) if d.get('summary') else AuditBibliographySummary(),
            trust=d.get('trust'),
            warning=d.get('warning'),
        )

@dataclass
class AwesomeListSearchList:
    description: Optional[str] = None
    fullName: Optional[str] = None
    lastSyncedAt: Optional[str] = None
    name: Optional[str] = None
    projectsCount: Optional[int] = None
    source: Optional[str] = None
    stars: Optional[int] = None
    topics: list[str] = field(default_factory=list)
    url: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "AwesomeListSearchList | None":
        if d is None:
            return None
        return cls(
            description=d.get('description'),
            fullName=d.get('fullName'),
            lastSyncedAt=d.get('lastSyncedAt'),
            name=d.get('name'),
            projectsCount=d.get('projectsCount'),
            source=d.get('source'),
            stars=d.get('stars'),
            topics=list(d.get('topics') or []),
            url=d.get('url'),
        )

@dataclass
class AwesomeListSearchResponse:
    hints: dict[str, Any] = field(default_factory=dict)
    lists: list[AwesomeListSearchList] = field(default_factory=list)
    provider: Optional[str] = None
    query: Optional[str] = None
    resultCount: Optional[int] = None
    trust: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "AwesomeListSearchResponse | None":
        if d is None:
            return None
        return cls(
            hints=dict(d.get('hints') or {}),
            lists=[AwesomeListSearchList.from_dict(i) for i in (d.get('lists') or [])],
            provider=d.get('provider'),
            query=d.get('query'),
            resultCount=d.get('resultCount'),
            trust=d.get('trust'),
        )

@dataclass
class Body:
    family: Optional[str] = None
    origin: Optional[str] = None
    origin_id: Optional[str] = None
    weights: list[int] = field(default_factory=list)

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "Body | None":
        if d is None:
            return None
        return cls(
            family=d.get('family'),
            origin=d.get('origin'),
            origin_id=d.get('origin_id'),
            weights=list(d.get('weights') or []),
        )

@dataclass
class BrandResearchPalette:
    brightness: Optional[int] = None
    hex: Optional[str] = None
    name: Optional[str] = None
    role: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "BrandResearchPalette | None":
        if d is None:
            return None
        return cls(
            brightness=d.get('brightness'),
            hex=d.get('hex'),
            name=d.get('name'),
            role=d.get('role'),
        )

@dataclass
class BrandResearchResponse:
    brand_portal_resource: Optional[str] = None
    cache_age: Optional[int] = None
    colors: Optional[Colors] = None
    coverage: Optional[Coverage] = None
    design_tokens: dict[str, Any] = field(default_factory=dict)
    guidelines_url: Optional[str] = None
    identity: Optional[Identity] = None
    logos: Optional[Logos] = None
    social: Optional[Social] = None
    sources: list[BrandResearchSource] = field(default_factory=list)
    suggestion: Optional[str] = None
    tone_of_voice: Optional[ToneOfVoice] = None
    trust: Optional[str] = None
    typography: Optional[Typography] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "BrandResearchResponse | None":
        if d is None:
            return None
        return cls(
            brand_portal_resource=d.get('brand_portal_resource'),
            cache_age=d.get('cache_age'),
            colors=Colors.from_dict(d.get('colors')) if d.get('colors') else None,
            coverage=Coverage.from_dict(d.get('coverage')) if d.get('coverage') else None,
            design_tokens=dict(d.get('design_tokens') or {}),
            guidelines_url=d.get('guidelines_url'),
            identity=Identity.from_dict(d.get('identity')) if d.get('identity') else None,
            logos=Logos.from_dict(d.get('logos')) if d.get('logos') else None,
            social=Social.from_dict(d.get('social')) if d.get('social') else None,
            sources=[BrandResearchSource.from_dict(i) for i in (d.get('sources') or [])],
            suggestion=d.get('suggestion'),
            tone_of_voice=ToneOfVoice.from_dict(d.get('tone_of_voice')) if d.get('tone_of_voice') else None,
            trust=d.get('trust'),
            typography=Typography.from_dict(d.get('typography')) if d.get('typography') else None,
        )

@dataclass
class BrandResearchScale:
    font_size: Optional[str] = None
    level: Optional[str] = None
    line_height: Optional[str] = None
    weight: Optional[int] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "BrandResearchScale | None":
        if d is None:
            return None
        return cls(
            font_size=d.get('font_size'),
            level=d.get('level'),
            line_height=d.get('line_height'),
            weight=d.get('weight'),
        )

@dataclass
class BrandResearchSource:
    fields: list[str] = field(default_factory=list)
    name: Optional[str] = None
    scrapeQuality: Optional[str] = None
    url: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "BrandResearchSource | None":
        if d is None:
            return None
        return cls(
            fields=list(d.get('fields') or []),
            name=d.get('name'),
            scrapeQuality=d.get('scrapeQuality'),
            url=d.get('url'),
        )

@dataclass
class Citation:
    accessedDate: Optional[str] = None
    formatted: Optional[Formatted] = None
    metadata: Optional[Metadata] = None
    url: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "Citation | None":
        if d is None:
            return None
        return cls(
            accessedDate=d.get('accessedDate'),
            formatted=Formatted.from_dict(d.get('formatted')) if d.get('formatted') else None,
            metadata=Metadata.from_dict(d.get('metadata')) if d.get('metadata') else None,
            url=d.get('url'),
        )

@dataclass
class CitationGraphCitedby:
    abstract: Optional[str] = None
    authors: list[str] = field(default_factory=list)
    citationCount: Optional[int] = None
    citationIntents: list[str] = field(default_factory=list)
    doi: Optional[str] = None
    isInDoaj: Optional[bool] = None
    isInfluential: Optional[bool] = None
    journal: Optional[str] = None
    openAccess: Optional[bool] = None
    pdfUrl: Optional[str] = None
    source: Optional[str] = None
    title: Optional[str] = None
    tldr: Optional[str] = None
    url: Optional[str] = None
    year: Optional[int] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "CitationGraphCitedby | None":
        if d is None:
            return None
        return cls(
            abstract=d.get('abstract'),
            authors=list(d.get('authors') or []),
            citationCount=d.get('citationCount'),
            citationIntents=list(d.get('citationIntents') or []),
            doi=d.get('doi'),
            isInDoaj=d.get('isInDoaj'),
            isInfluential=d.get('isInfluential'),
            journal=d.get('journal'),
            openAccess=d.get('openAccess'),
            pdfUrl=d.get('pdfUrl'),
            source=d.get('source'),
            title=d.get('title'),
            tldr=d.get('tldr'),
            url=d.get('url'),
            year=d.get('year'),
        )

@dataclass
class CitationGraphResponse:
    citedBy: list[CitationGraphCitedby] = field(default_factory=list)
    citedByCount: Optional[int] = None
    direction: Optional[str] = None
    provider: Optional[str] = None
    references: list[CitationGraphCitedby] = field(default_factory=list)
    referencesCount: Optional[int] = None
    seed: Optional[str] = None
    trust: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "CitationGraphResponse | None":
        if d is None:
            return None
        return cls(
            citedBy=[CitationGraphCitedby.from_dict(i) for i in (d.get('citedBy') or [])],
            citedByCount=d.get('citedByCount'),
            direction=d.get('direction'),
            provider=d.get('provider'),
            references=[CitationGraphCitedby.from_dict(i) for i in (d.get('references') or [])],
            referencesCount=d.get('referencesCount'),
            seed=d.get('seed'),
            trust=d.get('trust'),
        )

@dataclass
class ClinicalSearchResponse:
    hints: dict[str, Any] = field(default_factory=dict)
    provider: Optional[str] = None
    query: Optional[str] = None
    resultCount: Optional[int] = None
    trials: list[ClinicalSearchTrial] = field(default_factory=list)
    trust: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "ClinicalSearchResponse | None":
        if d is None:
            return None
        return cls(
            hints=dict(d.get('hints') or {}),
            provider=d.get('provider'),
            query=d.get('query'),
            resultCount=d.get('resultCount'),
            trials=[ClinicalSearchTrial.from_dict(i) for i in (d.get('trials') or [])],
            trust=d.get('trust'),
        )

@dataclass
class ClinicalSearchTrial:
    conditions: list[str] = field(default_factory=list)
    hasResults: Optional[bool] = None
    interventions: list[str] = field(default_factory=list)
    nctId: Optional[str] = None
    phases: list[str] = field(default_factory=list)
    source: Optional[str] = None
    sponsor: Optional[str] = None
    startDate: Optional[str] = None
    status: Optional[str] = None
    title: Optional[str] = None
    url: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "ClinicalSearchTrial | None":
        if d is None:
            return None
        return cls(
            conditions=list(d.get('conditions') or []),
            hasResults=d.get('hasResults'),
            interventions=list(d.get('interventions') or []),
            nctId=d.get('nctId'),
            phases=list(d.get('phases') or []),
            source=d.get('source'),
            sponsor=d.get('sponsor'),
            startDate=d.get('startDate'),
            status=d.get('status'),
            title=d.get('title'),
            url=d.get('url'),
        )

@dataclass
class Colors:
    accent: Optional[str] = None
    background: Optional[str] = None
    palette: list[BrandResearchPalette] = field(default_factory=list)
    primary: Optional[str] = None
    secondary: Optional[str] = None
    surface: Optional[str] = None
    text: Optional[str] = None
    text_secondary: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "Colors | None":
        if d is None:
            return None
        return cls(
            accent=d.get('accent'),
            background=d.get('background'),
            palette=[BrandResearchPalette.from_dict(i) for i in (d.get('palette') or [])],
            primary=d.get('primary'),
            secondary=d.get('secondary'),
            surface=d.get('surface'),
            text=d.get('text'),
            text_secondary=d.get('text_secondary'),
        )

@dataclass
class Community:
    hasCodeOfConduct: Optional[bool] = None
    hasContributing: Optional[bool] = None
    hasLicense: Optional[bool] = None
    hasReadme: Optional[bool] = None
    healthPercentage: Optional[int] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "Community | None":
        if d is None:
            return None
        return cls(
            hasCodeOfConduct=d.get('hasCodeOfConduct'),
            hasContributing=d.get('hasContributing'),
            hasLicense=d.get('hasLicense'),
            hasReadme=d.get('hasReadme'),
            healthPercentage=d.get('healthPercentage'),
        )

@dataclass
class CompanyReconArchiveUrl:
    category: Optional[str] = None
    mime_type: Optional[str] = None
    status_code: Optional[str] = None
    timestamp: Optional[str] = None
    url: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "CompanyReconArchiveUrl | None":
        if d is None:
            return None
        return cls(
            category=d.get('category'),
            mime_type=d.get('mime_type'),
            status_code=d.get('status_code'),
            timestamp=d.get('timestamp'),
            url=d.get('url'),
        )

@dataclass
class CompanyReconCertSan:
    domain: Optional[str] = None
    issuer: Optional[str] = None
    logged_at: Optional[str] = None
    not_after: Optional[str] = None
    not_before: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "CompanyReconCertSan | None":
        if d is None:
            return None
        return cls(
            domain=d.get('domain'),
            issuer=d.get('issuer'),
            logged_at=d.get('logged_at'),
            not_after=d.get('not_after'),
            not_before=d.get('not_before'),
        )

@dataclass
class CompanyReconPhaseError:
    error: Optional[str] = None
    phase: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "CompanyReconPhaseError | None":
        if d is None:
            return None
        return cls(
            error=d.get('error'),
            phase=d.get('phase'),
        )

@dataclass
class CompanyReconResponse:
    archive_urls: list[CompanyReconArchiveUrl] = field(default_factory=list)
    cache_age: Optional[int] = None
    cert_sans: list[CompanyReconCertSan] = field(default_factory=list)
    domain: Optional[str] = None
    phase_errors: list[CompanyReconPhaseError] = field(default_factory=list)
    profile: Optional[Profile] = None
    sources: list[CompanyReconSource] = field(default_factory=list)
    subdomains: list[CompanyReconSubdomain] = field(default_factory=list)
    target: Optional[str] = None
    trust: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "CompanyReconResponse | None":
        if d is None:
            return None
        return cls(
            archive_urls=[CompanyReconArchiveUrl.from_dict(i) for i in (d.get('archive_urls') or [])],
            cache_age=d.get('cache_age'),
            cert_sans=[CompanyReconCertSan.from_dict(i) for i in (d.get('cert_sans') or [])],
            domain=d.get('domain'),
            phase_errors=[CompanyReconPhaseError.from_dict(i) for i in (d.get('phase_errors') or [])],
            profile=Profile.from_dict(d.get('profile')) if d.get('profile') else None,
            sources=[CompanyReconSource.from_dict(i) for i in (d.get('sources') or [])],
            subdomains=[CompanyReconSubdomain.from_dict(i) for i in (d.get('subdomains') or [])],
            target=d.get('target'),
            trust=d.get('trust'),
        )

@dataclass
class CompanyReconSource:
    name: Optional[str] = None
    phase: Optional[str] = None
    url: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "CompanyReconSource | None":
        if d is None:
            return None
        return cls(
            name=d.get('name'),
            phase=d.get('phase'),
            url=d.get('url'),
        )

@dataclass
class CompanyReconSubdomain:
    source: Optional[str] = None
    subdomain: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "CompanyReconSubdomain | None":
        if d is None:
            return None
        return cls(
            source=d.get('source'),
            subdomain=d.get('subdomain'),
        )

@dataclass
class ConflictOfInterest:
    authorAffiliation: Optional[str] = None
    citedEntityName: Optional[str] = None
    confidence: Optional[str] = None
    conflictType: Optional[str] = None
    detected: Optional[bool] = None
    evidence: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "ConflictOfInterest | None":
        if d is None:
            return None
        return cls(
            authorAffiliation=d.get('authorAffiliation'),
            citedEntityName=d.get('citedEntityName'),
            confidence=d.get('confidence'),
            conflictType=d.get('conflictType'),
            detected=d.get('detected'),
            evidence=d.get('evidence'),
        )

@dataclass
class Coverage:
    colors: Optional[str] = None
    logos: Optional[str] = None
    tone_of_voice: Optional[str] = None
    typography: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "Coverage | None":
        if d is None:
            return None
        return cls(
            colors=d.get('colors'),
            logos=d.get('logos'),
            tone_of_voice=d.get('tone_of_voice'),
            typography=d.get('typography'),
        )

@dataclass
class Dark:
    format: Optional[str] = None
    height: Optional[int] = None
    url: Optional[str] = None
    width: Optional[int] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "Dark | None":
        if d is None:
            return None
        return cls(
            format=d.get('format'),
            height=d.get('height'),
            url=d.get('url'),
            width=d.get('width'),
        )

@dataclass
class Divergence:
    confidence: Optional[str] = None
    confidence_rationale: Optional[str] = None
    consensus_points: list[str] = field(default_factory=list)
    contradictions: list[ResearchPanelContradiction] = field(default_factory=list)
    unique_to_model: dict[str, Any] = field(default_factory=dict)

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "Divergence | None":
        if d is None:
            return None
        return cls(
            confidence=d.get('confidence'),
            confidence_rationale=d.get('confidence_rationale'),
            consensus_points=list(d.get('consensus_points') or []),
            contradictions=[ResearchPanelContradiction.from_dict(i) for i in (d.get('contradictions') or [])],
            unique_to_model=dict(d.get('unique_to_model') or {}),
        )

@dataclass
class DosAndDonts:
    donts: list[str] = field(default_factory=list)
    dos: list[str] = field(default_factory=list)

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "DosAndDonts | None":
        if d is None:
            return None
        return cls(
            donts=list(d.get('donts') or []),
            dos=list(d.get('dos') or []),
        )

@dataclass
class EconSearchResponse:
    country: Optional[str] = None
    hints: dict[str, Any] = field(default_factory=dict)
    mode: Optional[str] = None
    provider: Optional[str] = None
    query: Optional[str] = None
    resultCount: Optional[int] = None
    results: list[EconSearchResult] = field(default_factory=list)
    seriesId: Optional[str] = None
    truncationWarning: Optional[str] = None
    trust: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "EconSearchResponse | None":
        if d is None:
            return None
        return cls(
            country=d.get('country'),
            hints=dict(d.get('hints') or {}),
            mode=d.get('mode'),
            provider=d.get('provider'),
            query=d.get('query'),
            resultCount=d.get('resultCount'),
            results=[EconSearchResult.from_dict(i) for i in (d.get('results') or [])],
            seriesId=d.get('seriesId'),
            truncationWarning=d.get('truncationWarning'),
            trust=d.get('trust'),
        )

@dataclass
class EconSearchResult:
    available: Optional[bool] = None
    date: Optional[str] = None
    frequency: Optional[str] = None
    lastUpdated: Optional[str] = None
    notes: Optional[str] = None
    popularity: Optional[int] = None
    seriesId: Optional[str] = None
    source: Optional[str] = None
    title: Optional[str] = None
    units: Optional[str] = None
    value: Optional[float] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "EconSearchResult | None":
        if d is None:
            return None
        return cls(
            available=d.get('available'),
            date=d.get('date'),
            frequency=d.get('frequency'),
            lastUpdated=d.get('lastUpdated'),
            notes=d.get('notes'),
            popularity=d.get('popularity'),
            seriesId=d.get('seriesId'),
            source=d.get('source'),
            title=d.get('title'),
            units=d.get('units'),
            value=d.get('value'),
        )

@dataclass
class Engagement:
    commentCount: Optional[int] = None
    likeCount: Optional[int] = None
    points: Optional[int] = None
    replyCount: Optional[int] = None
    repostCount: Optional[int] = None
    score: Optional[float] = None
    viewCount: Optional[int] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "Engagement | None":
        if d is None:
            return None
        return cls(
            commentCount=d.get('commentCount'),
            likeCount=d.get('likeCount'),
            points=d.get('points'),
            replyCount=d.get('replyCount'),
            repostCount=d.get('repostCount'),
            score=d.get('score'),
            viewCount=d.get('viewCount'),
        )

@dataclass
class FilingSearchFiling:
    accession: Optional[str] = None
    cik: Optional[str] = None
    company: Optional[str] = None
    concept: Optional[str] = None
    description: Optional[str] = None
    filingDate: Optional[str] = None
    formType: Optional[str] = None
    periodOfReport: Optional[str] = None
    source: Optional[str] = None
    unit: Optional[str] = None
    url: Optional[str] = None
    value: Optional[float] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "FilingSearchFiling | None":
        if d is None:
            return None
        return cls(
            accession=d.get('accession'),
            cik=d.get('cik'),
            company=d.get('company'),
            concept=d.get('concept'),
            description=d.get('description'),
            filingDate=d.get('filingDate'),
            formType=d.get('formType'),
            periodOfReport=d.get('periodOfReport'),
            source=d.get('source'),
            unit=d.get('unit'),
            url=d.get('url'),
            value=d.get('value'),
        )

@dataclass
class FilingSearchResponse:
    filings: list[FilingSearchFiling] = field(default_factory=list)
    hints: dict[str, Any] = field(default_factory=dict)
    provider: Optional[str] = None
    query: Optional[str] = None
    resultCount: Optional[int] = None
    trust: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "FilingSearchResponse | None":
        if d is None:
            return None
        return cls(
            filings=[FilingSearchFiling.from_dict(i) for i in (d.get('filings') or [])],
            hints=dict(d.get('hints') or {}),
            provider=d.get('provider'),
            query=d.get('query'),
            resultCount=d.get('resultCount'),
            trust=d.get('trust'),
        )

@dataclass
class FormatBibliographyResponse:
    bibliography: Optional[str] = None
    entryCount: Optional[int] = None
    sessionId: Optional[str] = None
    style: Optional[str] = None
    trust: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "FormatBibliographyResponse | None":
        if d is None:
            return None
        return cls(
            bibliography=d.get('bibliography'),
            entryCount=d.get('entryCount'),
            sessionId=d.get('sessionId'),
            style=d.get('style'),
            trust=d.get('trust'),
        )

@dataclass
class Formatted:
    apa: Optional[str] = None
    bibtex: Optional[str] = None
    mla: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "Formatted | None":
        if d is None:
            return None
        return cls(
            apa=d.get('apa'),
            bibtex=d.get('bibtex'),
            mla=d.get('mla'),
        )

@dataclass
class ForumSignals:
    authorName: Optional[str] = None
    comments: Optional[int] = None
    credibilityNote: Optional[str] = None
    datePublished: Optional[str] = None
    platform: Optional[str] = None
    topComments: list[ScrapePageTopcomment] = field(default_factory=list)
    upvotes: Optional[int] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "ForumSignals | None":
        if d is None:
            return None
        return cls(
            authorName=d.get('authorName'),
            comments=d.get('comments'),
            credibilityNote=d.get('credibilityNote'),
            datePublished=d.get('datePublished'),
            platform=d.get('platform'),
            topComments=[ScrapePageTopcomment.from_dict(i) for i in (d.get('topComments') or [])],
            upvotes=d.get('upvotes'),
        )

@dataclass
class GetMyAnalyticsResponse:
    analytics: Optional[Analytics] = None
    reason: Optional[str] = None
    status: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "GetMyAnalyticsResponse | None":
        if d is None:
            return None
        return cls(
            analytics=Analytics.from_dict(d.get('analytics')) if d.get('analytics') else None,
            reason=d.get('reason'),
            status=d.get('status'),
        )

@dataclass
class GetResearchSessionErrorpattern:
    affectedUrls: list[str] = field(default_factory=list)
    count: Optional[int] = None
    kind: Optional[str] = None
    lastSeen: Optional[str] = None
    suggestion: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "GetResearchSessionErrorpattern | None":
        if d is None:
            return None
        return cls(
            affectedUrls=list(d.get('affectedUrls') or []),
            count=d.get('count'),
            kind=d.get('kind'),
            lastSeen=d.get('lastSeen'),
            suggestion=d.get('suggestion'),
        )

@dataclass
class GetResearchSessionGap:
    description: Optional[str] = None
    foundInStep: Optional[int] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "GetResearchSessionGap | None":
        if d is None:
            return None
        return cls(
            description=d.get('description'),
            foundInStep=d.get('foundInStep'),
        )

@dataclass
class GetResearchSessionLaststep:
    branchId: Optional[str] = None
    confidence: Optional[str] = None
    description: Optional[str] = None
    isRevision: Optional[bool] = None
    reasoning: Optional[str] = None
    rejectedApproaches: list[str] = field(default_factory=list)
    revisesStep: Optional[int] = None
    stepNumber: Optional[int] = None
    supersededBy: Optional[int] = None
    timestamp: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "GetResearchSessionLaststep | None":
        if d is None:
            return None
        return cls(
            branchId=d.get('branchId'),
            confidence=d.get('confidence'),
            description=d.get('description'),
            isRevision=d.get('isRevision'),
            reasoning=d.get('reasoning'),
            rejectedApproaches=list(d.get('rejectedApproaches') or []),
            revisesStep=d.get('revisesStep'),
            stepNumber=d.get('stepNumber'),
            supersededBy=d.get('supersededBy'),
            timestamp=d.get('timestamp'),
        )

@dataclass
class GetResearchSessionResponse:
    errorPatterns: list[GetResearchSessionErrorpattern] = field(default_factory=list)
    gaps: list[GetResearchSessionGap] = field(default_factory=list)
    lastSteps: list[GetResearchSessionLaststep] = field(default_factory=list)
    providerStats: dict[str, Any] = field(default_factory=dict)
    researchGoal: Optional[str] = None
    responseMode: Optional[str] = None
    sessionId: Optional[str] = None
    sources: list[GetResearchSessionSource] = field(default_factory=list)
    startedAt: Optional[str] = None
    step: Optional[GetResearchSessionLaststep] = None
    stepCount: Optional[int] = None
    stepIndex: list[GetResearchSessionStepindex] = field(default_factory=list)
    summary: Optional[str] = None
    trust: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "GetResearchSessionResponse | None":
        if d is None:
            return None
        return cls(
            errorPatterns=[GetResearchSessionErrorpattern.from_dict(i) for i in (d.get('errorPatterns') or [])],
            gaps=[GetResearchSessionGap.from_dict(i) for i in (d.get('gaps') or [])],
            lastSteps=[GetResearchSessionLaststep.from_dict(i) for i in (d.get('lastSteps') or [])],
            providerStats=dict(d.get('providerStats') or {}),
            researchGoal=d.get('researchGoal'),
            responseMode=d.get('responseMode'),
            sessionId=d.get('sessionId'),
            sources=[GetResearchSessionSource.from_dict(i) for i in (d.get('sources') or [])],
            startedAt=d.get('startedAt'),
            step=GetResearchSessionLaststep.from_dict(d.get('step')) if d.get('step') else None,
            stepCount=d.get('stepCount'),
            stepIndex=[GetResearchSessionStepindex.from_dict(i) for i in (d.get('stepIndex') or [])],
            summary=d.get('summary'),
            trust=d.get('trust'),
        )

@dataclass
class GetResearchSessionSource:
    foundInStep: Optional[int] = None
    relevance: Optional[str] = None
    title: Optional[str] = None
    url: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "GetResearchSessionSource | None":
        if d is None:
            return None
        return cls(
            foundInStep=d.get('foundInStep'),
            relevance=d.get('relevance'),
            title=d.get('title'),
            url=d.get('url'),
        )

@dataclass
class GetResearchSessionStepindex:
    branchId: Optional[str] = None
    confidence: Optional[str] = None
    oneLiner: Optional[str] = None
    stepNumber: Optional[int] = None
    supersededBy: Optional[int] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "GetResearchSessionStepindex | None":
        if d is None:
            return None
        return cls(
            branchId=d.get('branchId'),
            confidence=d.get('confidence'),
            oneLiner=d.get('oneLiner'),
            stepNumber=d.get('stepNumber'),
            supersededBy=d.get('supersededBy'),
        )

@dataclass
class GithubTrustSignals:
    community: Optional[Community] = None
    contributorCount: Optional[int] = None
    owner: Optional[Owner] = None
    releaseCount: Optional[int] = None
    repo: Optional[Repo] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "GithubTrustSignals | None":
        if d is None:
            return None
        return cls(
            community=Community.from_dict(d.get('community')) if d.get('community') else None,
            contributorCount=d.get('contributorCount'),
            owner=Owner.from_dict(d.get('owner')) if d.get('owner') else None,
            releaseCount=d.get('releaseCount'),
            repo=Repo.from_dict(d.get('repo')) if d.get('repo') else None,
        )

@dataclass
class Identity:
    description: Optional[str] = None
    domain: Optional[str] = None
    founded: Optional[int] = None
    industry: Optional[str] = None
    location: Optional[Location] = None
    name: Optional[str] = None
    tagline: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "Identity | None":
        if d is None:
            return None
        return cls(
            description=d.get('description'),
            domain=d.get('domain'),
            founded=d.get('founded'),
            industry=d.get('industry'),
            location=Location.from_dict(d.get('location')) if d.get('location') else None,
            name=d.get('name'),
            tagline=d.get('tagline'),
        )

@dataclass
class ImageSearchImage:
    contextLink: Optional[str] = None
    displayLink: Optional[str] = None
    fileSize: Optional[str] = None
    height: Optional[int] = None
    link: Optional[str] = None
    thumbnailLink: Optional[str] = None
    title: Optional[str] = None
    width: Optional[int] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "ImageSearchImage | None":
        if d is None:
            return None
        return cls(
            contextLink=d.get('contextLink'),
            displayLink=d.get('displayLink'),
            fileSize=d.get('fileSize'),
            height=d.get('height'),
            link=d.get('link'),
            thumbnailLink=d.get('thumbnailLink'),
            title=d.get('title'),
            width=d.get('width'),
        )

@dataclass
class ImageSearchResponse:
    hints: dict[str, Any] = field(default_factory=dict)
    images: list[ImageSearchImage] = field(default_factory=list)
    query: Optional[str] = None
    resultCount: Optional[int] = None
    trust: Optional[str] = None
    warning: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "ImageSearchResponse | None":
        if d is None:
            return None
        return cls(
            hints=dict(d.get('hints') or {}),
            images=[ImageSearchImage.from_dict(i) for i in (d.get('images') or [])],
            query=d.get('query'),
            resultCount=d.get('resultCount'),
            trust=d.get('trust'),
            warning=d.get('warning'),
        )

@dataclass
class LegalSearchCas:
    caseName: Optional[str] = None
    citation: Optional[str] = None
    citationCount: Optional[int] = None
    court: Optional[str] = None
    courtId: Optional[str] = None
    dateFiled: Optional[str] = None
    docketNumber: Optional[str] = None
    source: Optional[str] = None
    url: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "LegalSearchCas | None":
        if d is None:
            return None
        return cls(
            caseName=d.get('caseName'),
            citation=d.get('citation'),
            citationCount=d.get('citationCount'),
            court=d.get('court'),
            courtId=d.get('courtId'),
            dateFiled=d.get('dateFiled'),
            docketNumber=d.get('docketNumber'),
            source=d.get('source'),
            url=d.get('url'),
        )

@dataclass
class LegalSearchResponse:
    cases: list[LegalSearchCas] = field(default_factory=list)
    hints: dict[str, Any] = field(default_factory=dict)
    provider: Optional[str] = None
    query: Optional[str] = None
    resultCount: Optional[int] = None
    trust: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "LegalSearchResponse | None":
        if d is None:
            return None
        return cls(
            cases=[LegalSearchCas.from_dict(i) for i in (d.get('cases') or [])],
            hints=dict(d.get('hints') or {}),
            provider=d.get('provider'),
            query=d.get('query'),
            resultCount=d.get('resultCount'),
            trust=d.get('trust'),
        )

@dataclass
class LocalSearchPlace:
    address: Optional[str] = None
    categories: list[str] = field(default_factory=list)
    description: Optional[str] = None
    hours: list[str] = field(default_factory=list)
    id: Optional[str] = None
    lat: Optional[float] = None
    lon: Optional[float] = None
    name: Optional[str] = None
    phone: Optional[str] = None
    rating: Optional[float] = None
    ratingCount: Optional[int] = None
    source: Optional[str] = None
    website: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "LocalSearchPlace | None":
        if d is None:
            return None
        return cls(
            address=d.get('address'),
            categories=list(d.get('categories') or []),
            description=d.get('description'),
            hours=list(d.get('hours') or []),
            id=d.get('id'),
            lat=d.get('lat'),
            lon=d.get('lon'),
            name=d.get('name'),
            phone=d.get('phone'),
            rating=d.get('rating'),
            ratingCount=d.get('ratingCount'),
            source=d.get('source'),
            website=d.get('website'),
        )

@dataclass
class LocalSearchResponse:
    hints: dict[str, Any] = field(default_factory=dict)
    places: list[LocalSearchPlace] = field(default_factory=list)
    provider: Optional[str] = None
    query: Optional[str] = None
    resultCount: Optional[int] = None
    trust: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "LocalSearchResponse | None":
        if d is None:
            return None
        return cls(
            hints=dict(d.get('hints') or {}),
            places=[LocalSearchPlace.from_dict(i) for i in (d.get('places') or [])],
            provider=d.get('provider'),
            query=d.get('query'),
            resultCount=d.get('resultCount'),
            trust=d.get('trust'),
        )

@dataclass
class Location:
    city: Optional[str] = None
    country_code: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "Location | None":
        if d is None:
            return None
        return cls(
            city=d.get('city'),
            country_code=d.get('country_code'),
        )

@dataclass
class Logos:
    dark: Optional[Dark] = None
    favicon: Optional[str] = None
    icon: Optional[Dark] = None
    og_image: Optional[str] = None
    primary: Optional[Dark] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "Logos | None":
        if d is None:
            return None
        return cls(
            dark=Dark.from_dict(d.get('dark')) if d.get('dark') else None,
            favicon=d.get('favicon'),
            icon=Dark.from_dict(d.get('icon')) if d.get('icon') else None,
            og_image=d.get('og_image'),
            primary=Dark.from_dict(d.get('primary')) if d.get('primary') else None,
        )

@dataclass
class MemoryRecallMemory:
    createdAt: Optional[str] = None
    id: Optional[str] = None
    note: Optional[str] = None
    tags: list[str] = field(default_factory=list)
    tenantId: Optional[str] = None
    topic: Optional[str] = None
    url: Optional[str] = None
    userId: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "MemoryRecallMemory | None":
        if d is None:
            return None
        return cls(
            createdAt=d.get('createdAt'),
            id=d.get('id'),
            note=d.get('note'),
            tags=list(d.get('tags') or []),
            tenantId=d.get('tenantId'),
            topic=d.get('topic'),
            url=d.get('url'),
            userId=d.get('userId'),
        )

@dataclass
class MemoryRecallResponse:
    count: Optional[int] = None
    memories: list[MemoryRecallMemory] = field(default_factory=list)
    reason: Optional[str] = None
    status: Optional[str] = None
    trust: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "MemoryRecallResponse | None":
        if d is None:
            return None
        return cls(
            count=d.get('count'),
            memories=[MemoryRecallMemory.from_dict(i) for i in (d.get('memories') or [])],
            reason=d.get('reason'),
            status=d.get('status'),
            trust=d.get('trust'),
        )

@dataclass
class MemorySaveResponse:
    createdAt: Optional[str] = None
    id: Optional[str] = None
    reason: Optional[str] = None
    status: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "MemorySaveResponse | None":
        if d is None:
            return None
        return cls(
            createdAt=d.get('createdAt'),
            id=d.get('id'),
            reason=d.get('reason'),
            status=d.get('status'),
        )

@dataclass
class Meta:
    cached: Optional[bool] = None
    cost_breakdown: list[ResearchPanelCostBreakdown] = field(default_factory=list)
    dry_run: Optional[bool] = None
    estimated_cost_usd: Optional[float] = None
    models_failed: Optional[int] = None
    models_queried: Optional[int] = None
    models_succeeded: Optional[int] = None
    total_tokens_used: Optional[int] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "Meta | None":
        if d is None:
            return None
        return cls(
            cached=d.get('cached'),
            cost_breakdown=[ResearchPanelCostBreakdown.from_dict(i) for i in (d.get('cost_breakdown') or [])],
            dry_run=d.get('dry_run'),
            estimated_cost_usd=d.get('estimated_cost_usd'),
            models_failed=d.get('models_failed'),
            models_queried=d.get('models_queried'),
            models_succeeded=d.get('models_succeeded'),
            total_tokens_used=d.get('total_tokens_used'),
        )

@dataclass
class Metadata:
    author: Optional[str] = None
    date: Optional[str] = None
    site: Optional[str] = None
    title: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "Metadata | None":
        if d is None:
            return None
        return cls(
            author=d.get('author'),
            date=d.get('date'),
            site=d.get('site'),
            title=d.get('title'),
        )

@dataclass
class MonarchSearchResponse:
    hints: dict[str, Any] = field(default_factory=dict)
    operation: Optional[str] = None
    provider: Optional[str] = None
    resultCount: Optional[int] = None
    results: list[MonarchSearchResult] = field(default_factory=list)
    trust: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "MonarchSearchResponse | None":
        if d is None:
            return None
        return cls(
            hints=dict(d.get('hints') or {}),
            operation=d.get('operation'),
            provider=d.get('provider'),
            resultCount=d.get('resultCount'),
            results=[MonarchSearchResult.from_dict(i) for i in (d.get('results') or [])],
            trust=d.get('trust'),
        )

@dataclass
class MonarchSearchResult:
    ancestorId: Optional[str] = None
    ancestorLabel: Optional[str] = None
    category: Optional[str] = None
    crossReferences: list[str] = field(default_factory=list)
    description: Optional[str] = None
    id: Optional[str] = None
    label: Optional[str] = None
    objectId: Optional[str] = None
    objectLabel: Optional[str] = None
    primaryKnowledgeSource: Optional[str] = None
    score: Optional[float] = None
    source: Optional[str] = None
    subjectId: Optional[str] = None
    subjectLabel: Optional[str] = None
    text: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "MonarchSearchResult | None":
        if d is None:
            return None
        return cls(
            ancestorId=d.get('ancestorId'),
            ancestorLabel=d.get('ancestorLabel'),
            category=d.get('category'),
            crossReferences=list(d.get('crossReferences') or []),
            description=d.get('description'),
            id=d.get('id'),
            label=d.get('label'),
            objectId=d.get('objectId'),
            objectLabel=d.get('objectLabel'),
            primaryKnowledgeSource=d.get('primaryKnowledgeSource'),
            score=d.get('score'),
            source=d.get('source'),
            subjectId=d.get('subjectId'),
            subjectLabel=d.get('subjectLabel'),
            text=d.get('text'),
        )

@dataclass
class MonitorQueryCheckNewresult:
    extraSnippets: list[str] = field(default_factory=list)
    publishedAt: Optional[str] = None
    snippet: Optional[str] = None
    title: Optional[str] = None
    url: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "MonitorQueryCheckNewresult | None":
        if d is None:
            return None
        return cls(
            extraSnippets=list(d.get('extraSnippets') or []),
            publishedAt=d.get('publishedAt'),
            snippet=d.get('snippet'),
            title=d.get('title'),
            url=d.get('url'),
        )

@dataclass
class MonitorQueryCheckResponse:
    lastRunAt: Optional[str] = None
    newCount: Optional[int] = None
    newResults: list[MonitorQueryCheckNewresult] = field(default_factory=list)
    provider: Optional[str] = None
    query: Optional[str] = None
    reason: Optional[str] = None
    status: Optional[str] = None
    trust: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "MonitorQueryCheckResponse | None":
        if d is None:
            return None
        return cls(
            lastRunAt=d.get('lastRunAt'),
            newCount=d.get('newCount'),
            newResults=[MonitorQueryCheckNewresult.from_dict(i) for i in (d.get('newResults') or [])],
            provider=d.get('provider'),
            query=d.get('query'),
            reason=d.get('reason'),
            status=d.get('status'),
            trust=d.get('trust'),
        )

@dataclass
class MonitorQuerySaveResponse:
    provider: Optional[str] = None
    query: Optional[str] = None
    reason: Optional[str] = None
    savedAt: Optional[str] = None
    seenCount: Optional[int] = None
    status: Optional[str] = None
    ttlDays: Optional[int] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "MonitorQuerySaveResponse | None":
        if d is None:
            return None
        return cls(
            provider=d.get('provider'),
            query=d.get('query'),
            reason=d.get('reason'),
            savedAt=d.get('savedAt'),
            seenCount=d.get('seenCount'),
            status=d.get('status'),
            ttlDays=d.get('ttlDays'),
        )

@dataclass
class NewsSearchArticle:
    engagement: Optional[Engagement] = None
    extraSnippets: list[str] = field(default_factory=list)
    isSocialMedia: Optional[bool] = None
    publishedAt: Optional[str] = None
    snippet: Optional[str] = None
    source: Optional[str] = None
    sourceType: Optional[str] = None
    title: Optional[str] = None
    url: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "NewsSearchArticle | None":
        if d is None:
            return None
        return cls(
            engagement=Engagement.from_dict(d.get('engagement')) if d.get('engagement') else None,
            extraSnippets=list(d.get('extraSnippets') or []),
            isSocialMedia=d.get('isSocialMedia'),
            publishedAt=d.get('publishedAt'),
            snippet=d.get('snippet'),
            source=d.get('source'),
            sourceType=d.get('sourceType'),
            title=d.get('title'),
            url=d.get('url'),
        )

@dataclass
class NewsSearchResponse:
    articles: list[NewsSearchArticle] = field(default_factory=list)
    hints: dict[str, Any] = field(default_factory=dict)
    query: Optional[str] = None
    resultCount: Optional[int] = None
    trust: Optional[str] = None
    warning: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "NewsSearchResponse | None":
        if d is None:
            return None
        return cls(
            articles=[NewsSearchArticle.from_dict(i) for i in (d.get('articles') or [])],
            hints=dict(d.get('hints') or {}),
            query=d.get('query'),
            resultCount=d.get('resultCount'),
            trust=d.get('trust'),
            warning=d.get('warning'),
        )

@dataclass
class Owner:
    createdAt: Optional[str] = None
    followers: Optional[int] = None
    isVerified: Optional[bool] = None
    login: Optional[str] = None
    publicRepos: Optional[int] = None
    type: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "Owner | None":
        if d is None:
            return None
        return cls(
            createdAt=d.get('createdAt'),
            followers=d.get('followers'),
            isVerified=d.get('isVerified'),
            login=d.get('login'),
            publicRepos=d.get('publicRepos'),
            type=d.get('type'),
        )

@dataclass
class PaperFulltextResponse:
    abstract: Optional[str] = None
    authors: list[str] = field(default_factory=list)
    citation: Optional[Citation] = None
    citationCount: Optional[int] = None
    content: Optional[str] = None
    doi: Optional[str] = None
    identifier: Optional[str] = None
    journal: Optional[str] = None
    metadataIncomplete: Optional[bool] = None
    openAccess: Optional[bool] = None
    pdfUrl: Optional[str] = None
    resolvedUrl: Optional[str] = None
    scrapeTier: Optional[str] = None
    source: Optional[str] = None
    title: Optional[str] = None
    tldr: Optional[str] = None
    truncated: Optional[bool] = None
    trust: Optional[str] = None
    year: Optional[int] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "PaperFulltextResponse | None":
        if d is None:
            return None
        return cls(
            abstract=d.get('abstract'),
            authors=list(d.get('authors') or []),
            citation=Citation.from_dict(d.get('citation')) if d.get('citation') else None,
            citationCount=d.get('citationCount'),
            content=d.get('content'),
            doi=d.get('doi'),
            identifier=d.get('identifier'),
            journal=d.get('journal'),
            metadataIncomplete=d.get('metadataIncomplete'),
            openAccess=d.get('openAccess'),
            pdfUrl=d.get('pdfUrl'),
            resolvedUrl=d.get('resolvedUrl'),
            scrapeTier=d.get('scrapeTier'),
            source=d.get('source'),
            title=d.get('title'),
            tldr=d.get('tldr'),
            truncated=d.get('truncated'),
            trust=d.get('trust'),
            year=d.get('year'),
        )

@dataclass
class PatentSearchAssigneecluster:
    assignee: Optional[str] = None
    count: Optional[int] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "PatentSearchAssigneecluster | None":
        if d is None:
            return None
        return cls(
            assignee=d.get('assignee'),
            count=d.get('count'),
        )

@dataclass
class PatentSearchPatent:
    abstract: Optional[str] = None
    assignee: Optional[str] = None
    filed: Optional[str] = None
    granted: Optional[str] = None
    inventor: Optional[str] = None
    number: Optional[str] = None
    pdf: Optional[str] = None
    status: Optional[str] = None
    title: Optional[str] = None
    url: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "PatentSearchPatent | None":
        if d is None:
            return None
        return cls(
            abstract=d.get('abstract'),
            assignee=d.get('assignee'),
            filed=d.get('filed'),
            granted=d.get('granted'),
            inventor=d.get('inventor'),
            number=d.get('number'),
            pdf=d.get('pdf'),
            status=d.get('status'),
            title=d.get('title'),
            url=d.get('url'),
        )

@dataclass
class PatentSearchResponse:
    assigneeClusters: list[PatentSearchAssigneecluster] = field(default_factory=list)
    hints: dict[str, Any] = field(default_factory=dict)
    patents: list[PatentSearchPatent] = field(default_factory=list)
    query: Optional[str] = None
    resultCount: Optional[int] = None
    searchType: Optional[str] = None
    searchUrl: Optional[str] = None
    source: Optional[str] = None
    trust: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "PatentSearchResponse | None":
        if d is None:
            return None
        return cls(
            assigneeClusters=[PatentSearchAssigneecluster.from_dict(i) for i in (d.get('assigneeClusters') or [])],
            hints=dict(d.get('hints') or {}),
            patents=[PatentSearchPatent.from_dict(i) for i in (d.get('patents') or [])],
            query=d.get('query'),
            resultCount=d.get('resultCount'),
            searchType=d.get('searchType'),
            searchUrl=d.get('searchUrl'),
            source=d.get('source'),
            trust=d.get('trust'),
        )

@dataclass
class Profile:
    summary: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "Profile | None":
        if d is None:
            return None
        return cls(
            summary=d.get('summary'),
        )

@dataclass
class Repo:
    archived: Optional[bool] = None
    createdAt: Optional[str] = None
    disabled: Optional[bool] = None
    fork: Optional[bool] = None
    forksCount: Optional[int] = None
    license: Optional[str] = None
    openIssuesCount: Optional[int] = None
    pushedAt: Optional[str] = None
    stargazersCount: Optional[int] = None
    topics: list[str] = field(default_factory=list)

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "Repo | None":
        if d is None:
            return None
        return cls(
            archived=d.get('archived'),
            createdAt=d.get('createdAt'),
            disabled=d.get('disabled'),
            fork=d.get('fork'),
            forksCount=d.get('forksCount'),
            license=d.get('license'),
            openIssuesCount=d.get('openIssuesCount'),
            pushedAt=d.get('pushedAt'),
            stargazersCount=d.get('stargazersCount'),
            topics=list(d.get('topics') or []),
        )

@dataclass
class ResearchExportResponse:
    document: Optional[str] = None
    exportedAt: Optional[str] = None
    format: Optional[str] = None
    researchGoal: Optional[str] = None
    sessionId: Optional[str] = None
    sourceCount: Optional[int] = None
    startedAt: Optional[str] = None
    stepCount: Optional[int] = None
    tenantId: Optional[str] = None
    trust: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "ResearchExportResponse | None":
        if d is None:
            return None
        return cls(
            document=d.get('document'),
            exportedAt=d.get('exportedAt'),
            format=d.get('format'),
            researchGoal=d.get('researchGoal'),
            sessionId=d.get('sessionId'),
            sourceCount=d.get('sourceCount'),
            startedAt=d.get('startedAt'),
            stepCount=d.get('stepCount'),
            tenantId=d.get('tenantId'),
            trust=d.get('trust'),
        )

@dataclass
class ResearchPanelContradiction:
    claim: Optional[str] = None
    positions: dict[str, Any] = field(default_factory=dict)

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "ResearchPanelContradiction | None":
        if d is None:
            return None
        return cls(
            claim=d.get('claim'),
            positions=dict(d.get('positions') or {}),
        )

@dataclass
class ResearchPanelCostBreakdown:
    model_id: Optional[str] = None
    provider: Optional[str] = None
    tokens_in: Optional[int] = None
    tokens_out: Optional[int] = None
    usd: Optional[float] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "ResearchPanelCostBreakdown | None":
        if d is None:
            return None
        return cls(
            model_id=d.get('model_id'),
            provider=d.get('provider'),
            tokens_in=d.get('tokens_in'),
            tokens_out=d.get('tokens_out'),
            usd=d.get('usd'),
        )

@dataclass
class ResearchPanelPanel:
    error: Optional[str] = None
    latency_ms: Optional[int] = None
    model_id: Optional[str] = None
    provider: Optional[str] = None
    response: Optional[str] = None
    tokens_used: Optional[int] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "ResearchPanelPanel | None":
        if d is None:
            return None
        return cls(
            error=d.get('error'),
            latency_ms=d.get('latency_ms'),
            model_id=d.get('model_id'),
            provider=d.get('provider'),
            response=d.get('response'),
            tokens_used=d.get('tokens_used'),
        )

@dataclass
class ResearchPanelResponse:
    _meta: Optional[Meta] = None
    divergence: Optional[Divergence] = None
    dry_run: Optional[bool] = None
    panel: list[ResearchPanelPanel] = field(default_factory=list)
    query: Optional[str] = None
    trust: Optional[str] = None
    would_call: list[ResearchPanelWouldCall] = field(default_factory=list)

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "ResearchPanelResponse | None":
        if d is None:
            return None
        return cls(
            _meta=Meta.from_dict(d.get('_meta')) if d.get('_meta') else None,
            divergence=Divergence.from_dict(d.get('divergence')) if d.get('divergence') else None,
            dry_run=d.get('dry_run'),
            panel=[ResearchPanelPanel.from_dict(i) for i in (d.get('panel') or [])],
            query=d.get('query'),
            trust=d.get('trust'),
            would_call=[ResearchPanelWouldCall.from_dict(i) for i in (d.get('would_call') or [])],
        )

@dataclass
class ResearchPanelWouldCall:
    model_id: Optional[str] = None
    provider: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "ResearchPanelWouldCall | None":
        if d is None:
            return None
        return cls(
            model_id=d.get('model_id'),
            provider=d.get('provider'),
        )

@dataclass
class ScrapePageHighlight:
    score: Optional[float] = None
    startTime: Optional[str] = None
    text: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "ScrapePageHighlight | None":
        if d is None:
            return None
        return cls(
            score=d.get('score'),
            startTime=d.get('startTime'),
            text=d.get('text'),
        )

@dataclass
class ScrapePageMatch:
    offset: Optional[int] = None
    text: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "ScrapePageMatch | None":
        if d is None:
            return None
        return cls(
            offset=d.get('offset'),
            text=d.get('text'),
        )

@dataclass
class ScrapePageMetadata:
    author: Optional[str] = None
    publishedDate: Optional[str] = None
    siteName: Optional[str] = None
    title: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "ScrapePageMetadata | None":
        if d is None:
            return None
        return cls(
            author=d.get('author'),
            publishedDate=d.get('publishedDate'),
            siteName=d.get('siteName'),
            title=d.get('title'),
        )

@dataclass
class ScrapePageOutline:
    heading: Optional[str] = None
    level: Optional[int] = None
    offset: Optional[int] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "ScrapePageOutline | None":
        if d is None:
            return None
        return cls(
            heading=d.get('heading'),
            level=d.get('level'),
            offset=d.get('offset'),
        )

@dataclass
class ScrapePageResponse:
    authenticated: Optional[bool] = None
    authorityTier: Optional[str] = None
    citation: Optional[Citation] = None
    content: Optional[str] = None
    contentLength: Optional[int] = None
    contentSizeBytes: Optional[int] = None
    contentType: Optional[str] = None
    detectedDoi: Optional[str] = None
    domainCategory: Optional[str] = None
    estimatedTokens: Optional[int] = None
    extractedBy: Optional[str] = None
    extractionQuality: Optional[str] = None
    forumSignals: Optional[ForumSignals] = None
    githubTrustSignals: Optional[GithubTrustSignals] = None
    highlights: list[ScrapePageHighlight] = field(default_factory=list)
    httpStatus: Optional[int] = None
    loginHint: Optional[str] = None
    loginRequired: Optional[bool] = None
    matches: list[ScrapePageMatch] = field(default_factory=list)
    maxLengthApplied: Optional[int] = None
    metadata: Optional[ScrapePageMetadata] = None
    nextOffset: Optional[int] = None
    offset: Optional[int] = None
    outline: list[ScrapePageOutline] = field(default_factory=list)
    paywallSuspected: Optional[bool] = None
    raw: Optional[bool] = None
    retractionStatus: Optional[Any] = None
    sizeCategory: Optional[str] = None
    sourceType: Optional[str] = None
    sparsityWarning: Optional[str] = None
    structuredData: Optional[StructuredData] = None
    totalLength: Optional[int] = None
    truncated: Optional[bool] = None
    trust: Optional[str] = None
    url: Optional[str] = None
    wordCount: Optional[int] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "ScrapePageResponse | None":
        if d is None:
            return None
        return cls(
            authenticated=d.get('authenticated'),
            authorityTier=d.get('authorityTier'),
            citation=Citation.from_dict(d.get('citation')) if d.get('citation') else None,
            content=d.get('content'),
            contentLength=d.get('contentLength'),
            contentSizeBytes=d.get('contentSizeBytes'),
            contentType=d.get('contentType'),
            detectedDoi=d.get('detectedDoi'),
            domainCategory=d.get('domainCategory'),
            estimatedTokens=d.get('estimatedTokens'),
            extractedBy=d.get('extractedBy'),
            extractionQuality=d.get('extractionQuality'),
            forumSignals=ForumSignals.from_dict(d.get('forumSignals')) if d.get('forumSignals') else None,
            githubTrustSignals=GithubTrustSignals.from_dict(d.get('githubTrustSignals')) if d.get('githubTrustSignals') else None,
            highlights=[ScrapePageHighlight.from_dict(i) for i in (d.get('highlights') or [])],
            httpStatus=d.get('httpStatus'),
            loginHint=d.get('loginHint'),
            loginRequired=d.get('loginRequired'),
            matches=[ScrapePageMatch.from_dict(i) for i in (d.get('matches') or [])],
            maxLengthApplied=d.get('maxLengthApplied'),
            metadata=ScrapePageMetadata.from_dict(d.get('metadata')) if d.get('metadata') else None,
            nextOffset=d.get('nextOffset'),
            offset=d.get('offset'),
            outline=[ScrapePageOutline.from_dict(i) for i in (d.get('outline') or [])],
            paywallSuspected=d.get('paywallSuspected'),
            raw=d.get('raw'),
            retractionStatus=d.get('retractionStatus') or None,
            sizeCategory=d.get('sizeCategory'),
            sourceType=d.get('sourceType'),
            sparsityWarning=d.get('sparsityWarning'),
            structuredData=StructuredData.from_dict(d.get('structuredData')) if d.get('structuredData') else None,
            totalLength=d.get('totalLength'),
            truncated=d.get('truncated'),
            trust=d.get('trust'),
            url=d.get('url'),
            wordCount=d.get('wordCount'),
        )

@dataclass
class ScrapePageTopcomment:
    author: Optional[str] = None
    body: Optional[str] = None
    created: Optional[str] = None
    permalink: Optional[str] = None
    score: Optional[int] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "ScrapePageTopcomment | None":
        if d is None:
            return None
        return cls(
            author=d.get('author'),
            body=d.get('body'),
            created=d.get('created'),
            permalink=d.get('permalink'),
            score=d.get('score'),
        )

@dataclass
class SearchAndScrapeComponent:
    autoFormatted: Optional[bool] = None
    card: dict[str, Any] = field(default_factory=dict)
    label: Optional[str] = None
    sourceRefs: list[str] = field(default_factory=list)
    table: dict[str, Any] = field(default_factory=dict)
    title: Optional[str] = None
    type: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "SearchAndScrapeComponent | None":
        if d is None:
            return None
        return cls(
            autoFormatted=d.get('autoFormatted'),
            card=dict(d.get('card') or {}),
            label=d.get('label'),
            sourceRefs=list(d.get('sourceRefs') or []),
            table=dict(d.get('table') or {}),
            title=d.get('title'),
            type=d.get('type'),
        )

@dataclass
class SearchAndScrapeRecommendation:
    reason: Optional[str] = None
    score: Optional[float] = None
    title: Optional[str] = None
    url: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "SearchAndScrapeRecommendation | None":
        if d is None:
            return None
        return cls(
            reason=d.get('reason'),
            score=d.get('score'),
            title=d.get('title'),
            url=d.get('url'),
        )

@dataclass
class SearchAndScrapeResponse:
    combinedContent: Optional[str] = None
    components: list[SearchAndScrapeComponent] = field(default_factory=list)
    hints: dict[str, Any] = field(default_factory=dict)
    loginHint: Optional[str] = None
    note: Optional[str] = None
    qualityDominanceWarning: Optional[str] = None
    query: Optional[str] = None
    recommendations: list[SearchAndScrapeRecommendation] = field(default_factory=list)
    scrapeFailures: list[SearchAndScrapeScrapefailure] = field(default_factory=list)
    sizeMetadata: Optional[SizeMetadata] = None
    sourceCount: Optional[int] = None
    sources: list[SearchAndScrapeSource] = field(default_factory=list)
    status: Optional[str] = None
    summary: Optional[Summary] = None
    trust: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "SearchAndScrapeResponse | None":
        if d is None:
            return None
        return cls(
            combinedContent=d.get('combinedContent'),
            components=[SearchAndScrapeComponent.from_dict(i) for i in (d.get('components') or [])],
            hints=dict(d.get('hints') or {}),
            loginHint=d.get('loginHint'),
            note=d.get('note'),
            qualityDominanceWarning=d.get('qualityDominanceWarning'),
            query=d.get('query'),
            recommendations=[SearchAndScrapeRecommendation.from_dict(i) for i in (d.get('recommendations') or [])],
            scrapeFailures=[SearchAndScrapeScrapefailure.from_dict(i) for i in (d.get('scrapeFailures') or [])],
            sizeMetadata=SizeMetadata.from_dict(d.get('sizeMetadata')) if d.get('sizeMetadata') else None,
            sourceCount=d.get('sourceCount'),
            sources=[SearchAndScrapeSource.from_dict(i) for i in (d.get('sources') or [])],
            status=d.get('status'),
            summary=Summary.from_dict(d.get('summary')) if d.get('summary') else None,
            trust=d.get('trust'),
        )

@dataclass
class SearchAndScrapeScrapefailure:
    kind: Optional[str] = None
    reason: Optional[str] = None
    retryable: Optional[bool] = None
    suggestedAction: Optional[str] = None
    url: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "SearchAndScrapeScrapefailure | None":
        if d is None:
            return None
        return cls(
            kind=d.get('kind'),
            reason=d.get('reason'),
            retryable=d.get('retryable'),
            suggestedAction=d.get('suggestedAction'),
            url=d.get('url'),
        )

@dataclass
class SearchAndScrapeSource:
    authorityTier: Optional[str] = None
    claimSignal: Optional[str] = None
    content: Optional[str] = None
    contentType: Optional[str] = None
    domainCategory: Optional[str] = None
    extractionQuality: Optional[str] = None
    keySentences: list[str] = field(default_factory=list)
    paywallSuspected: Optional[bool] = None
    publishedAt: Optional[str] = None
    scores: dict[str, Any] = field(default_factory=dict)
    sourceType: Optional[str] = None
    title: Optional[str] = None
    trust: Optional[str] = None
    url: Optional[str] = None
    wordCount: Optional[int] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "SearchAndScrapeSource | None":
        if d is None:
            return None
        return cls(
            authorityTier=d.get('authorityTier'),
            claimSignal=d.get('claimSignal'),
            content=d.get('content'),
            contentType=d.get('contentType'),
            domainCategory=d.get('domainCategory'),
            extractionQuality=d.get('extractionQuality'),
            keySentences=list(d.get('keySentences') or []),
            paywallSuspected=d.get('paywallSuspected'),
            publishedAt=d.get('publishedAt'),
            scores=dict(d.get('scores') or {}),
            sourceType=d.get('sourceType'),
            title=d.get('title'),
            trust=d.get('trust'),
            url=d.get('url'),
            wordCount=d.get('wordCount'),
        )

@dataclass
class SequentialSearchCoverage:
    domainSpread: Optional[float] = None
    dominantDomain: Optional[str] = None
    gaps: list[str] = field(default_factory=list)
    sourceCount: Optional[int] = None
    sourceTypes: dict[str, Any] = field(default_factory=dict)
    uniqueDomains: Optional[int] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "SequentialSearchCoverage | None":
        if d is None:
            return None
        return cls(
            domainSpread=d.get('domainSpread'),
            dominantDomain=d.get('dominantDomain'),
            gaps=list(d.get('gaps') or []),
            sourceCount=d.get('sourceCount'),
            sourceTypes=dict(d.get('sourceTypes') or {}),
            uniqueDomains=d.get('uniqueDomains'),
        )

@dataclass
class SequentialSearchRefinementresult:
    error: Optional[str] = None
    query: Optional[str] = None
    resultCount: Optional[int] = None
    results: list[SequentialSearchResult] = field(default_factory=list)

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "SequentialSearchRefinementresult | None":
        if d is None:
            return None
        return cls(
            error=d.get('error'),
            query=d.get('query'),
            resultCount=d.get('resultCount'),
            results=[SequentialSearchResult.from_dict(i) for i in (d.get('results') or [])],
        )

@dataclass
class SequentialSearchResponse:
    completedAt: Optional[str] = None
    coverage: Optional[SequentialSearchCoverage] = None
    currentStep: Optional[int] = None
    depth: Optional[str] = None
    gaps: list[GetResearchSessionGap] = field(default_factory=list)
    isComplete: Optional[bool] = None
    lastSteps: list[GetResearchSessionLaststep] = field(default_factory=list)
    refinementNote: Optional[str] = None
    refinementQueries: list[str] = field(default_factory=list)
    refinementResults: list[SequentialSearchRefinementresult] = field(default_factory=list)
    refinementWarning: Optional[str] = None
    researchGoal: Optional[str] = None
    responseMode: Optional[str] = None
    sessionId: Optional[str] = None
    sources: list[GetResearchSessionSource] = field(default_factory=list)
    startedAt: Optional[str] = None
    stepIndex: list[GetResearchSessionStepindex] = field(default_factory=list)
    steps: list[GetResearchSessionStepindex] = field(default_factory=list)
    summary: Optional[str] = None
    totalStepsEstimate: Optional[int] = None
    trust: Optional[str] = None
    warning: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "SequentialSearchResponse | None":
        if d is None:
            return None
        return cls(
            completedAt=d.get('completedAt'),
            coverage=SequentialSearchCoverage.from_dict(d.get('coverage')) if d.get('coverage') else None,
            currentStep=d.get('currentStep'),
            depth=d.get('depth'),
            gaps=[GetResearchSessionGap.from_dict(i) for i in (d.get('gaps') or [])],
            isComplete=d.get('isComplete'),
            lastSteps=[GetResearchSessionLaststep.from_dict(i) for i in (d.get('lastSteps') or [])],
            refinementNote=d.get('refinementNote'),
            refinementQueries=list(d.get('refinementQueries') or []),
            refinementResults=[SequentialSearchRefinementresult.from_dict(i) for i in (d.get('refinementResults') or [])],
            refinementWarning=d.get('refinementWarning'),
            researchGoal=d.get('researchGoal'),
            responseMode=d.get('responseMode'),
            sessionId=d.get('sessionId'),
            sources=[GetResearchSessionSource.from_dict(i) for i in (d.get('sources') or [])],
            startedAt=d.get('startedAt'),
            stepIndex=[GetResearchSessionStepindex.from_dict(i) for i in (d.get('stepIndex') or [])],
            steps=[GetResearchSessionStepindex.from_dict(i) for i in (d.get('steps') or [])],
            summary=d.get('summary'),
            totalStepsEstimate=d.get('totalStepsEstimate'),
            trust=d.get('trust'),
            warning=d.get('warning'),
        )

@dataclass
class SequentialSearchResult:
    publishedAt: Optional[str] = None
    snippet: Optional[str] = None
    title: Optional[str] = None
    url: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "SequentialSearchResult | None":
        if d is None:
            return None
        return cls(
            publishedAt=d.get('publishedAt'),
            snippet=d.get('snippet'),
            title=d.get('title'),
            url=d.get('url'),
        )

@dataclass
class SiteLoginResponse:
    capturedAt: Optional[str] = None
    cookieCount: Optional[int] = None
    domain: Optional[str] = None
    expiresAt: Optional[str] = None
    kind: Optional[str] = None
    reason: Optional[str] = None
    source: Optional[str] = None
    status: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "SiteLoginResponse | None":
        if d is None:
            return None
        return cls(
            capturedAt=d.get('capturedAt'),
            cookieCount=d.get('cookieCount'),
            domain=d.get('domain'),
            expiresAt=d.get('expiresAt'),
            kind=d.get('kind'),
            reason=d.get('reason'),
            source=d.get('source'),
            status=d.get('status'),
        )

@dataclass
class SiteLogoutResponse:
    domain: Optional[str] = None
    reason: Optional[str] = None
    removed: Optional[bool] = None
    removedCookies: Optional[bool] = None
    removedProfile: Optional[bool] = None
    status: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "SiteLogoutResponse | None":
        if d is None:
            return None
        return cls(
            domain=d.get('domain'),
            reason=d.get('reason'),
            removed=d.get('removed'),
            removedCookies=d.get('removedCookies'),
            removedProfile=d.get('removedProfile'),
            status=d.get('status'),
        )

@dataclass
class SizeMetadata:
    estimatedTokens: Optional[int] = None
    sizeCategory: Optional[str] = None
    totalLength: Optional[int] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "SizeMetadata | None":
        if d is None:
            return None
        return cls(
            estimatedTokens=d.get('estimatedTokens'),
            sizeCategory=d.get('sizeCategory'),
            totalLength=d.get('totalLength'),
        )

@dataclass
class Social:
    facebook: Optional[str] = None
    github: Optional[str] = None
    instagram: Optional[str] = None
    linkedin: Optional[str] = None
    twitter: Optional[str] = None
    youtube: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "Social | None":
        if d is None:
            return None
        return cls(
            facebook=d.get('facebook'),
            github=d.get('github'),
            instagram=d.get('instagram'),
            linkedin=d.get('linkedin'),
            twitter=d.get('twitter'),
            youtube=d.get('youtube'),
        )

@dataclass
class StructuredData:
    citation: dict[str, Any] = field(default_factory=dict)
    jsonLd: list[Any] = field(default_factory=list)
    openGraph: dict[str, Any] = field(default_factory=dict)

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "StructuredData | None":
        if d is None:
            return None
        return cls(
            citation=dict(d.get('citation') or {}),
            jsonLd=list(d.get('jsonLd') or []),
            openGraph=dict(d.get('openGraph') or {}),
        )

@dataclass
class Summary:
    processingTimeMs: Optional[int] = None
    sparseSources: Optional[int] = None
    urlsFailed: Optional[int] = None
    urlsReplaced: Optional[int] = None
    urlsScraped: Optional[int] = None
    urlsSearched: Optional[int] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "Summary | None":
        if d is None:
            return None
        return cls(
            processingTimeMs=d.get('processingTimeMs'),
            sparseSources=d.get('sparseSources'),
            urlsFailed=d.get('urlsFailed'),
            urlsReplaced=d.get('urlsReplaced'),
            urlsScraped=d.get('urlsScraped'),
            urlsSearched=d.get('urlsSearched'),
        )

@dataclass
class ToneOfVoice:
    attributes: list[str] = field(default_factory=list)
    dos_and_donts: Optional[DosAndDonts] = None
    summary: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "ToneOfVoice | None":
        if d is None:
            return None
        return cls(
            attributes=list(d.get('attributes') or []),
            dos_and_donts=DosAndDonts.from_dict(d.get('dos_and_donts')) if d.get('dos_and_donts') else None,
            summary=d.get('summary'),
        )

@dataclass
class Typography:
    body: Optional[Body] = None
    google_fonts_url: Optional[str] = None
    heading: Optional[Body] = None
    mono: Optional[Body] = None
    scale: list[BrandResearchScale] = field(default_factory=list)

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "Typography | None":
        if d is None:
            return None
        return cls(
            body=Body.from_dict(d.get('body')) if d.get('body') else None,
            google_fonts_url=d.get('google_fonts_url'),
            heading=Body.from_dict(d.get('heading')) if d.get('heading') else None,
            mono=Body.from_dict(d.get('mono')) if d.get('mono') else None,
            scale=[BrandResearchScale.from_dict(i) for i in (d.get('scale') or [])],
        )

@dataclass
class VerifyCitationResponse:
    archivedUrl: Optional[str] = None
    authenticityCaveat: Optional[str] = None
    claim: Optional[str] = None
    claimCheckSkipped: Optional[bool] = None
    claimCheckSkippedReason: Optional[str] = None
    claimEvidence: list[str] = field(default_factory=list)
    claimFetchError: Optional[str] = None
    claimSourceUrl: Optional[str] = None
    claimSupport: Optional[str] = None
    conflictOfInterest: Optional[ConflictOfInterest] = None
    contentWords: Optional[int] = None
    contrastSignal: Optional[bool] = None
    detectedDoi: Optional[str] = None
    exists: Optional[bool] = None
    finalUrl: Optional[str] = None
    httpStatus: Optional[int] = None
    input: Optional[str] = None
    inputType: Optional[str] = None
    linkFailure: Optional[str] = None
    linkOutcome: Optional[str] = None
    matchConfidence: Optional[str] = None
    matchedRecord: Optional[Any] = None
    possibleMatch: dict[str, Any] = field(default_factory=dict)
    provenance: list[str] = field(default_factory=list)
    retractionCheck: Optional[str] = None
    retractionCheckReason: Optional[str] = None
    retractionStatus: Optional[RetractionStatus] = None
    sparsityNote: Optional[str] = None
    titleMatch: Optional[str] = None
    trust: Optional[str] = None
    verificationReason: Optional[str] = None
    verificationStatus: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "VerifyCitationResponse | None":
        if d is None:
            return None
        return cls(
            archivedUrl=d.get('archivedUrl'),
            authenticityCaveat=d.get('authenticityCaveat'),
            claim=d.get('claim'),
            claimCheckSkipped=d.get('claimCheckSkipped'),
            claimCheckSkippedReason=d.get('claimCheckSkippedReason'),
            claimEvidence=list(d.get('claimEvidence') or []),
            claimFetchError=d.get('claimFetchError'),
            claimSourceUrl=d.get('claimSourceUrl'),
            claimSupport=d.get('claimSupport'),
            conflictOfInterest=ConflictOfInterest.from_dict(d.get('conflictOfInterest')) if d.get('conflictOfInterest') else None,
            contentWords=d.get('contentWords'),
            contrastSignal=d.get('contrastSignal'),
            detectedDoi=d.get('detectedDoi'),
            exists=d.get('exists'),
            finalUrl=d.get('finalUrl'),
            httpStatus=d.get('httpStatus'),
            input=d.get('input'),
            inputType=d.get('inputType'),
            linkFailure=d.get('linkFailure'),
            linkOutcome=d.get('linkOutcome'),
            matchConfidence=d.get('matchConfidence'),
            matchedRecord=d.get('matchedRecord') or None,
            possibleMatch=dict(d.get('possibleMatch') or {}),
            provenance=list(d.get('provenance') or []),
            retractionCheck=d.get('retractionCheck'),
            retractionCheckReason=d.get('retractionCheckReason'),
            retractionStatus=RetractionStatus.from_dict(d.get('retractionStatus')) if d.get('retractionStatus') else None,
            sparsityNote=d.get('sparsityNote'),
            titleMatch=d.get('titleMatch'),
            trust=d.get('trust'),
            verificationReason=d.get('verificationReason'),
            verificationStatus=d.get('verificationStatus'),
        )

@dataclass
class VerifyRecommendationConflictOfInterest:
    authorAffiliation: Optional[str] = None
    citedEntityName: Optional[str] = None
    confidence: Optional[str] = None
    conflictType: Optional[str] = None
    detected: Optional[bool] = None
    evidence: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "VerifyRecommendationConflictOfInterest | None":
        if d is None:
            return None
        return cls(
            authorAffiliation=d.get('authorAffiliation'),
            citedEntityName=d.get('citedEntityName'),
            confidence=d.get('confidence'),
            conflictType=d.get('conflictType'),
            detected=d.get('detected'),
            evidence=d.get('evidence'),
        )

@dataclass
class VerifyRecommendationCorroborationsearch:
    agreeCount: Optional[int] = None
    disagreeCount: Optional[int] = None
    flags: list[str] = field(default_factory=list)
    lens: Optional[str] = None
    query: Optional[str] = None
    resultCount: Optional[int] = None
    silentCount: Optional[int] = None
    topResults: list[Any] = field(default_factory=list)

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "VerifyRecommendationCorroborationsearch | None":
        if d is None:
            return None
        return cls(
            agreeCount=d.get('agreeCount'),
            disagreeCount=d.get('disagreeCount'),
            flags=list(d.get('flags') or []),
            lens=d.get('lens'),
            query=d.get('query'),
            resultCount=d.get('resultCount'),
            silentCount=d.get('silentCount'),
            topResults=list(d.get('topResults') or []),
        )

@dataclass
class VerifyRecommendationRecommendation:
    author: Optional[str] = None
    conflictOfInterest: Optional[VerifyRecommendationConflictOfInterest] = None
    corporateOwnershipSignal: dict[str, Any] = field(default_factory=dict)
    corroborationSearches: list[VerifyRecommendationCorroborationsearch] = field(default_factory=list)
    domainReputation: dict[str, Any] = field(default_factory=dict)
    finalUrl: Optional[str] = None
    flags: list[str] = field(default_factory=list)
    httpStatus: Optional[int] = None
    linkFailure: Optional[str] = None
    linkLive: Optional[bool] = None
    linkOutcome: Optional[str] = None
    reasons: list[str] = field(default_factory=list)
    selfPromotionSignal: dict[str, Any] = field(default_factory=dict)
    title: Optional[str] = None
    url: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "VerifyRecommendationRecommendation | None":
        if d is None:
            return None
        return cls(
            author=d.get('author'),
            conflictOfInterest=VerifyRecommendationConflictOfInterest.from_dict(d.get('conflictOfInterest')) if d.get('conflictOfInterest') else None,
            corporateOwnershipSignal=dict(d.get('corporateOwnershipSignal') or {}),
            corroborationSearches=[VerifyRecommendationCorroborationsearch.from_dict(i) for i in (d.get('corroborationSearches') or [])],
            domainReputation=dict(d.get('domainReputation') or {}),
            finalUrl=d.get('finalUrl'),
            flags=list(d.get('flags') or []),
            httpStatus=d.get('httpStatus'),
            linkFailure=d.get('linkFailure'),
            linkLive=d.get('linkLive'),
            linkOutcome=d.get('linkOutcome'),
            reasons=list(d.get('reasons') or []),
            selfPromotionSignal=dict(d.get('selfPromotionSignal') or {}),
            title=d.get('title'),
            url=d.get('url'),
        )

@dataclass
class VerifyRecommendationResponse:
    aggregateFlags: list[str] = field(default_factory=list)
    itemCount: Optional[int] = None
    recommendations: list[VerifyRecommendationRecommendation] = field(default_factory=list)
    trust: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "VerifyRecommendationResponse | None":
        if d is None:
            return None
        return cls(
            aggregateFlags=list(d.get('aggregateFlags') or []),
            itemCount=d.get('itemCount'),
            recommendations=[VerifyRecommendationRecommendation.from_dict(i) for i in (d.get('recommendations') or [])],
            trust=d.get('trust'),
        )

@dataclass
class WebSearchResponse:
    hints: dict[str, Any] = field(default_factory=dict)
    query: Optional[str] = None
    requestedNumResults: Optional[int] = None
    resultCount: Optional[int] = None
    results: list[WebSearchResult] = field(default_factory=list)
    trust: Optional[str] = None
    urls: list[str] = field(default_factory=list)

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "WebSearchResponse | None":
        if d is None:
            return None
        return cls(
            hints=dict(d.get('hints') or {}),
            query=d.get('query'),
            requestedNumResults=d.get('requestedNumResults'),
            resultCount=d.get('resultCount'),
            results=[WebSearchResult.from_dict(i) for i in (d.get('results') or [])],
            trust=d.get('trust'),
            urls=list(d.get('urls') or []),
        )

@dataclass
class WebSearchResult:
    claimSignal: Optional[str] = None
    displayLink: Optional[str] = None
    engagement: Optional[Engagement] = None
    extraSnippets: list[str] = field(default_factory=list)
    publishedAt: Optional[str] = None
    snippet: Optional[str] = None
    title: Optional[str] = None
    url: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "WebSearchResult | None":
        if d is None:
            return None
        return cls(
            claimSignal=d.get('claimSignal'),
            displayLink=d.get('displayLink'),
            engagement=Engagement.from_dict(d.get('engagement')) if d.get('engagement') else None,
            extraSnippets=list(d.get('extraSnippets') or []),
            publishedAt=d.get('publishedAt'),
            snippet=d.get('snippet'),
            title=d.get('title'),
            url=d.get('url'),
        )

@dataclass
class WorkspaceContributeResponse:
    id: Optional[str] = None
    reason: Optional[str] = None
    status: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "WorkspaceContributeResponse | None":
        if d is None:
            return None
        return cls(
            id=d.get('id'),
            reason=d.get('reason'),
            status=d.get('status'),
        )

@dataclass
class WorkspaceReadContribution:
    contributorTenant: Optional[str] = None
    contributorUser: Optional[str] = None
    createdAt: Optional[str] = None
    id: Optional[str] = None
    note: Optional[str] = None
    tags: list[str] = field(default_factory=list)
    url: Optional[str] = None
    workspaceId: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "WorkspaceReadContribution | None":
        if d is None:
            return None
        return cls(
            contributorTenant=d.get('contributorTenant'),
            contributorUser=d.get('contributorUser'),
            createdAt=d.get('createdAt'),
            id=d.get('id'),
            note=d.get('note'),
            tags=list(d.get('tags') or []),
            url=d.get('url'),
            workspaceId=d.get('workspaceId'),
        )

@dataclass
class WorkspaceReadResponse:
    contributions: list[WorkspaceReadContribution] = field(default_factory=list)
    count: Optional[int] = None
    status: Optional[str] = None
    trust: Optional[str] = None

    @classmethod
    def from_dict(cls, d: dict[str, Any] | None) -> "WorkspaceReadResponse | None":
        if d is None:
            return None
        return cls(
            contributions=[WorkspaceReadContribution.from_dict(i) for i in (d.get('contributions') or [])],
            count=d.get('count'),
            status=d.get('status'),
            trust=d.get('trust'),
        )



# ---------------------------------------------------------------------------
# Backward-compatible aliases — old names used by existing tests/code.
# The canonical names are the ones above (generated from the Go output schema).
# ---------------------------------------------------------------------------

# MCPError repr — include code so repr(err) shows the error code.
MCPError.__repr__ = lambda self: f"MCPError({self.message!r}, code={self.code!r})"


# RetractionStatus — the server exposes retractionStatus as a plain dict; this
# typed helper lets callers opt in to structured access without schema churn.
@dataclass
class RetractionStatus:
    """Typed view of a Crossref retraction record (plain dict in the server schema)."""

    retracted: Optional[bool] = None
    kind: Optional[str] = None
    date: Optional[str] = None
    noticeDoi: Optional[str] = None
    source: Optional[str] = None

    @classmethod
    def from_dict(cls, d: "dict[str, Any] | None") -> "RetractionStatus | None":
        if not d:
            return None
        return cls(
            retracted=d.get("retracted"),
            kind=d.get("kind"),
            date=d.get("date"),
            noticeDoi=d.get("noticeDoi"),
            source=d.get("source"),
        )


# Root response aliases (canonical: {ToolName}Response)
SearchResponse = WebSearchResponse
ScrapeResult = ScrapePageResponse
ArchiveResult = ArchiveSourceResponse
AuditBibliographyResult = AuditBibliographyResponse
VerifyResult = VerifyCitationResponse
SearchAndScrapeResult = SearchAndScrapeResponse

# AuditBibliographySummary — the audit_bibliography.summary schema has different
# fields from search_and_scrape.summary; define it explicitly to avoid dedup collision.
@dataclass
class AuditBibliographySummary:
    """Corpus-level counts from audit_bibliography."""

    total: int = 0
    retracted: int = 0
    deadLink: int = 0
    notFound: int = 0
    unchecked: int = 0
    mischaracterized: int = 0
    ok: int = 0
    claimCheckSkippedCount: int = 0
    thinContentCount: int = 0

    @classmethod
    def from_dict(cls, d: "dict[str, Any] | None") -> "AuditBibliographySummary":
        if not d:
            return cls()
        return cls(
            total=d.get("total") or 0,
            retracted=d.get("retracted") or 0,
            deadLink=d.get("deadLink") or 0,
            notFound=d.get("notFound") or 0,
            unchecked=d.get("unchecked") or 0,
            mischaracterized=d.get("mischaracterized") or 0,
            ok=d.get("ok") or 0,
            claimCheckSkippedCount=d.get("claimCheckSkippedCount") or 0,
            thinContentCount=d.get("thinContentCount") or 0,
        )


# Item / nested type aliases
SearchResult = WebSearchResult          # results[] item in web_search
AcademicPaper = AcademicSearchPaper     # papers[] item in academic_search
ImageResult = ImageSearchImage          # images[] item in image_search
NewsArticle = NewsSearchArticle         # articles[] item in news_search
BibEntryAudit = AuditBibliographyEntry  # entries[] item in audit_bibliography
AuditSummary = AuditBibliographySummary  # summary object in audit_bibliography
