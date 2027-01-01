# Community contributions and privacy (DRAFT)

**Review required; not accepted policy or permission to launch.** The owner has
not approved community contribution terms. This draft grants no rights, records
no consent, and changes no license. It makes no legal assurances or claims that
safeguards are implemented.
Public writes and community-data publication remain unapproved. Private pilots
must stay invitation-only, use participants' own synthetic data, and operate by
explicit agreement; participation grants no public redistribution rights.

## Proposed contributor terms for review

These terms describe a possible future opt-in process, not a submission offer.

- Submit only annotations you created and have authority to contribute. Access
  to a podcast does not establish rights to its audio or third-party material.
  Do not submit audio, transcripts, personal information, or private/tokenized
  feed identifiers.
- Before submitting, review the exact fields and intended uses, including public
  copying and redistribution. Any future contributor opt-in must be explicit
  and tied to approved, versioned terms. Reading this draft, using the software, or
  joining a pilot is not acceptance or consent to a new license.
- Contribution rights remain undecided. CC0 is an optional candidate for
  rights-holder and legal review, not the selected license or an existing grant.
  No data rights follow from the server's AGPL-3.0-only license, the SDK's
  MIT OR Apache-2.0 license, or the protocol's CC BY 4.0 license. Do not apply a
  future choice retroactively without the required permission.
- Operators would control their own service's moderation and publication. They
  could reject, correct, withhold, or remove submissions and suspend access under
  reviewed rules; submission would not guarantee publication. A dispute and
  removal contact must be established before public intake.
- Public copies may survive corrections or withdrawal. A tombstone or deletion
  can signal removal to cooperating mirrors, but cannot recall downloaded files,
  independent forks, caches, or backups, or promise revocation of rights already
  granted under any future approved terms.

## Proposed data boundaries

| Class | Intended boundary, subject to review |
| --- | --- |
| Public resolved exports | Allowlisted protocol fields only: version, episode key, resolved segment timing/category, and matching algorithm/anchors. No contributor identity, raw submissions, or moderation history. |
| Potential sanitized evidence | A separate, unapproved publication product. Require a reviewed schema, rights basis, specific opt-in, and privacy review before any export. Never treat it as part of resolved exports by default. |
| Private moderation and audit | Submitted evidence, operator-scoped contributor IDs, decisions, and necessary audit records. Restrict access and define retention; exclude from public exports and mirrors. |
| Secrets and excluded data | Never publicly export credentials, tokens, IP addresses, contact details, abuse reports, personal listening records, audio, or private feed data. Do not collect excluded material through contribution fields. Minimize operational logs separately. |

Matching is intended to run locally; contributing must remain separate from
listening. A future service must not require listening history, playback position,
or local file/rendition hashes for public lookup or submission. Episode lookups
can still reveal interests to a server, proxy, or CDN; hashing identifiers does
not make requests anonymous.

An operator-scoped contributor pseudonym would support moderation within that
instance, not a global listener identity. Any proposed public credit pseudonym
needs a separate choice and stated scope. Do not reuse IDs across operators or
link credit to audit identities by default; pseudonyms can still be identifiable.

## Operator checklist before any public intake

- [ ] Obtain owner approval and appropriate legal/privacy review of contribution
  rights, notices, jurisdiction, and the exact terms; leave existing licenses alone.
- [ ] Define the operator, contact, moderation/dispute process, field-level data
  uses, retention/deletion schedule (including backups), and access controls.
- [ ] Implement and verify explicit, versioned opt-in and a preview of public
  fields. Keep private pilots separate; do not migrate their records by assumption.
- [ ] Test export allowlists, evidence separation, pseudonym scopes, and log
  redaction with owned synthetic fixtures. Check origin, mirror, and edge behavior.
- [ ] Verify corrections/removals and tombstone propagation; document cache and
  mirror limits and handling of retained private audit records.
- [ ] Keep writes private and publication disabled until approval and checks are
  complete. Assess sanitized evidence separately; this checklist authorizes nothing.
