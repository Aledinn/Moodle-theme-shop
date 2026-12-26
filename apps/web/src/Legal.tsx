import { ThemePreference } from "./ThemePreference";
import { useEffect } from "react";

// Draft configuration: approve and archive each revision before public launch.
export const legal = {
  version: "2026-12-27-draft2",
  effectiveDate: "Pending operator approval",
  operator: "Pending operator name and address",
  contact: "Pending operator privacy, report and review contact",
  hosting: "Pending hosting provider, location and transfer details",
  licence: "Pending operator selection of a user-content download and reuse licence",
};

export const legalLinks = [
  { path: "/terms", title: "Terms of Use" },
  { path: "/privacy", title: "Privacy Notice" },
  { path: "/content-rules", title: "Content Rules" },
];

export function LegalLinks() {
  return <nav aria-label="Shop policies">{legalLinks.map(({ path, title }) => <p key={path}><a href={path}>{title}</a></p>)}</nav>;
}

export function LegalPage({ path }: { path: string }) {
  const title = legalLinks.find(link => link.path === path)!.title;
  useEffect(() => { document.title = `${title} · Moodle Theme Shop`; }, [title]);
  return <main className="theme-details account-page">
    <div className="page-navigation"><ThemePreference /></div>
    <a href="/account">Back to account</a> · <a href="/">Catalog</a>
    <h1>{title}</h1>
    <p>Version {legal.version}. Effective date: {legal.effectiveDate}.</p>
    <p>Draft awaiting operator and legal review. Operator: {legal.operator}. Contact: {legal.contact}.</p>
    {path === "/terms" && <>
      <h2>Beta service</h2><p>The shop may change, be interrupted or lose content. Keep your own copies. Mandatory rights and applicable liability remain protected.</p>
      <h2>Accounts and changes</h2><p>Keep your passkeys safe. Material changes to these terms or content rules will require a new explicit acceptance. You may delete your account instead.</p>
      <h2>Content ownership and permissions</h2><p>Uploaders retain ownership and must have permission to publish their work. Submission grants the shop the permissions necessary to store, review, display and distribute the submitted theme for the service. Public submissions are currently disabled.</p>
      <p>Download and reuse licence: {legal.licence}. The software repository licence covers repository software and does not determine the licence of user submissions.</p>
    </>}
    {path === "/privacy" && <>
      <h2>Data and purposes</h2><p>Accounts store an opaque identifier, nickname, role, status, passkey public credential data and creation times, session IDs, hashed session tokens and timestamps, temporary WebAuthn challenges, accepted agreement versions and timestamps. These support account operation, security and agreement records. No IP address is collected solely for acceptance evidence.</p>
      <p>Proposed legal bases awaiting review: performance of the account service for essential account data, legitimate security and accountability interests for security and agreement records, and explicit optional choice for recovery email. Reading this notice is informational.</p>
      <p>Recovery email is optional. When configured, the delivery provider processes the address and a time-limited link for verification or recovery. A pending address expires after 20 minutes. Removing an address clears it from the active shop and revokes outstanding links. Deleted rows can remain in database history until garbage collection. Offline codes and recovery tokens are stored as hashes.</p>
      <h2>Security and retention</h2><p>Passkey verification is required. Session cookies are HttpOnly and SameSite Strict, Secure on HTTPS, and sessions are revocable and expire after 30 days. Challenges expire within three minutes; expired rows are swept hourly. Sensitive account changes require recent verification. Requests necessarily reach the service and its infrastructure; security measures cannot guarantee anonymity.</p>
      <p>Account deletion removes account data, acceptance records, passkeys, sessions and pending challenges and recovery credentials. Deleted rows can remain in database history until garbage collection. Curated themes and author text are retained separately. Catalog backups exclude account tables and follow the operator retention window with an exception for the last verified backup. No account snapshot workflow is provisioned. Any full database backup requires a reviewed expiry and deletion reconciliation policy before rollout.</p>
      <p>Comments associate your nickname with the text and timestamps while the account exists. After deletion, published comments remain under “Deleted account” until removed by moderation or when the theme is removed. Pending comments are private to moderators. Reports may retain a staff-only snapshot of the reported revision after account deletion and are removed with the theme. A separate restricted moderation audit retains actions and decision reasons after removal. Free-text content may itself contain information you entered.</p>
      <h2>Recipients, transfers and rights</h2><p>Hosting and transfers: {legal.hosting}. Authorized operators may access service data as needed. Contact the operator for access, correction, erasure, restriction, portability, objection or complaints where applicable, including deletion when unable to sign in. You may also contact the applicable supervisory authority. Operator details and jurisdiction-specific rights and bases require approval.</p>
    </>}
    {path === "/content-rules" && <>
      <h2>Prohibited content and conduct</h2><p>Sexual or illegal content, harassment, threats, hate, doxxing, spam, malicious uploads, impersonation, rights violations and ban evasion are prohibited.</p>
      <h2>Moderation and review</h2><p>Submissions may be rejected or removed and accounts restricted for violations. Moderators record reasons for their decisions. Where commenting is available, use the report action on a comment. Public submission and commenting remain disabled pending the operator rollout. Use the operator contact above for issues that cannot be handled through the account panel.</p>
    </>}
    <LegalLinks />
  </main>;
}
