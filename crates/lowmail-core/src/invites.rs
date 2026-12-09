//! Calendar invitations in the reading pane, and the user's answers: the
//! engine builds the iTIP REPLY (see `calendar::build_reply`), sends it to
//! the organizer from the identity that was invited, keeps a copy in Sent
//! when asked, and remembers the answer per event (UID and RECURRENCE-ID)
//! with the SEQUENCE it answered, so the card shows it and tells when the
//! organizer changed the event since.

use std::collections::{HashMap, HashSet};

use mail_builder::MessageBuilder;
use mail_builder::headers::address::Address as MbAddress;
use mail_builder::headers::content_type::ContentType;
use mail_builder::headers::message_id::MessageId;
use mail_builder::headers::raw::Raw;
use mail_builder::headers::text::Text;
use mail_builder::mime::MimePart;
use serde::{Deserialize, Serialize};

use crate::calendar::{self, Method, MyResponse, PartStat};
use crate::compose;
use crate::error::{Error, Result};
use crate::mime::{self, ReadOptions};
use crate::model::{Address, Flags, FolderRole, MailEvent, Message};
use crate::service::MailClient;
use crate::smtp;

/// The kv key of the answers.
const RESPONSES: &str = "inviteResponses";
/// Answers remembered; the oldest are forgotten first.
const MAX_RESPONSES: usize = 2000;

#[derive(Debug, Clone, Serialize, Deserialize)]
struct Stored {
    sequence: u32,
    status: PartStat,
    at: i64,
}

/// What `calendar.respond` asks for.
#[derive(Debug, Clone, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Respond {
    pub folder: String,
    pub uid: u32,
    /// `Invite.part` and `Invite.uid` of the card.
    pub part: String,
    pub event_uid: String,
    pub status: PartStat,
    #[serde(default)]
    pub comment: Option<String>,
    /// The subject, in the interface's language ("Aceito: ..."); English
    /// when missing.
    #[serde(default)]
    pub subject: Option<String>,
    /// The "Keep a copy in Sent" setting.
    #[serde(default = "yes")]
    pub save_copy: bool,
}

fn yes() -> bool {
    true
}

/// What `calendar.respond` returns: the answer, and what became of the
/// event in the calendar when calendars are on (`dav`).
#[derive(Debug, Clone, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct Responded {
    #[serde(flatten)]
    pub response: MyResponse,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub calendar: Option<crate::dav::CalendarOutcome>,
}

fn one_line(s: &str) -> String {
    s.chars().map(|c| if c.is_control() { ' ' } else { c }).collect::<String>().trim().to_string()
}

fn mb_address(a: &Address) -> MbAddress<'static> {
    MbAddress::new_address(a.name.as_deref().map(one_line).filter(|n| !n.is_empty()), one_line(&a.email))
}

impl MailClient {
    /// The account's addresses (identities included), lower-cased.
    pub(crate) fn my_addresses(&self) -> HashSet<String> {
        let mut mine: HashSet<String> = self.identities().unwrap_or_default().into_iter().map(|i| i.email.trim().to_lowercase()).collect();
        mine.insert(self.account().email.trim().to_lowercase());
        mine
    }

    fn responses(&self) -> HashMap<String, Stored> {
        self.store().get_value(self.owner(), RESPONSES).ok().flatten().and_then(|v| serde_json::from_value(v).ok()).unwrap_or_default()
    }

    /// Fills in the parts of the invitation cards that depend on the user:
    /// which attendee they are, whether they can answer, and their answer.
    pub(crate) fn annotate_invites(&self, message: &mut Message) {
        if message.invites.is_empty() {
            return;
        }
        let mine = self.my_addresses();
        let responses = self.responses();
        for inv in &mut message.invites {
            for a in &mut inv.attendees {
                a.me = mine.contains(&a.email.to_lowercase());
            }
            inv.in_calendar = self.in_calendar(inv.uid.trim());
            let from_me = inv.organizer.as_ref().is_some_and(|o| mine.contains(&o.email.to_lowercase()));
            inv.can_respond = inv.method == Method::Request
                && inv.organizer.is_some()
                && !from_me
                && !inv.uid.is_empty()
                && inv.status.as_deref() != Some("cancelled");
            let listed = inv.attendees.iter().find(|a| a.me).map(|a| a.status).filter(|s| *s != PartStat::NeedsAction);
            inv.response = match responses.get(&inv.response_key()) {
                Some(s) if s.sequence >= inv.sequence => Some(MyResponse { status: s.status, at: Some(s.at), current: true }),
                // Answered an earlier version: what the organizer lists now
                // counts, if anything.
                Some(s) => Some(match listed {
                    Some(status) => MyResponse { status, at: None, current: true },
                    None => MyResponse { status: s.status, at: Some(s.at), current: false },
                }),
                None => listed.map(|status| MyResponse { status, at: None, current: true }),
            };
        }
    }

    /// Answers an invitation: sends the iTIP REPLY to the organizer and
    /// remembers the answer; with calendars on, the event goes into the
    /// calendar (or out of it, declined).
    pub async fn respond_invite(&self, r: Respond) -> Result<Responded> {
        if !matches!(r.status, PartStat::Accepted | PartStat::Tentative | PartStat::Declined) {
            return Err(Error::invalid("Answer with accepted, tentative or declined."));
        }
        let raw = self.raw(&r.folder, r.uid).await?;
        let gone = || Error::not_found("The invitation is no longer in this message.");
        let cal = calendar::calendar_in(&raw, &r.part, &r.event_uid).ok_or_else(gone)?;
        let mut invite = calendar::invite_from(&cal, &r.part).ok_or_else(gone)?;
        let message = mime::parse_message(&raw, &r.folder, r.uid, Flags::default(), &ReadOptions::default())?;
        let mut annotated = message.clone();
        annotated.invites = vec![invite.clone()];
        self.annotate_invites(&mut annotated);
        invite = annotated.invites.remove(0);
        if !invite.can_respond {
            return Err(Error::invalid("This invitation cannot be answered."));
        }
        let organizer = invite.organizer.clone().ok_or_else(gone)?;
        compose::validate_address(&organizer.email)?;

        // From the identity that was invited; the address the organizer
        // listed goes in the REPLY.
        let identities = self.identities()?;
        let invited = invite.attendees.iter().find(|a| a.me);
        let identity = invited
            .and_then(|a| identities.iter().find(|i| i.email.eq_ignore_ascii_case(&a.email)))
            .or_else(|| compose::pick_identity(&message, &identities));
        let from = identity
            .map(|i| Address::new(Some(i.name.clone()), i.email.clone()))
            .unwrap_or_else(|| Address::new(Some(self.account().name.clone()), self.account().email.clone()));
        compose::validate_address(&from.email)?;
        let attendee = Address::new(from.name.clone(), invited.map(|a| a.email.clone()).unwrap_or_else(|| from.email.clone()));

        let comment = r.comment.as_deref().map(str::trim).filter(|c| !c.is_empty()).map(|c| c.chars().take(4000).collect::<String>());
        let ics = calendar::build_reply(&cal, &attendee, r.status, comment.as_deref(), chrono::Utc::now().naive_utc()).ok_or_else(gone)?;
        let subject =
            r.subject.as_deref().map(one_line).filter(|s| !s.is_empty()).map(|s| s.chars().take(300).collect()).unwrap_or_else(|| {
                let verb = match r.status {
                    PartStat::Accepted => "Accepted",
                    PartStat::Tentative => "Tentative",
                    _ => "Declined",
                };
                format!("{verb}: {}", invite.summary)
            });
        let text = match &comment {
            Some(c) => format!("{subject}\n\n{c}\n"),
            None => format!("{subject}\n"),
        };
        let domain = from.email.rsplit('@').next().unwrap_or("lowmail.local").to_string();
        let message_id = format!("{}@{domain}", uuid::Uuid::new_v4());
        let mut builder = MessageBuilder::new()
            .from(mb_address(&from))
            .to(mb_address(&organizer))
            .subject(Text::new(subject))
            .message_id(MessageId::new(message_id.clone()))
            .date(chrono::Utc::now().timestamp())
            .header("User-Agent", Raw::new(format!("LowMail/{}", env!("CARGO_PKG_VERSION"))));
        if let Some(id) = message.summary.message_id.as_ref().map(|i| one_line(i)).filter(|i| !i.is_empty() && !i.contains(' ')) {
            builder = builder.in_reply_to(MessageId::new(id.clone())).references(MessageId::new(id));
        }
        let calendar_part =
            MimePart::new(ContentType::new("text/calendar").attribute("method", "REPLY").attribute("charset", "utf-8"), ics);
        let body = MimePart::new("multipart/alternative", vec![MimePart::new("text/plain", text), calendar_part]);
        let raw_reply =
            builder.body(body).write_to_vec().map_err(|e| Error::internal("Could not build the message.").with_detail(e.to_string()))?;
        smtp::send(self.account(), self.credentials(), &from.email, std::slice::from_ref(&organizer.email), &raw_reply).await?;

        if r.save_copy {
            match self.ensure_role(FolderRole::Sent).await {
                Ok(sent) => match self.append_unique(&sent, &["\\Seen"], &raw_reply, &message_id).await {
                    Ok(_) => self.emit(MailEvent::FolderChanged { folder: sent }),
                    Err(e) => tracing::warn!("invitation answer not saved in Sent: {}", e.detail.unwrap_or(e.message)),
                },
                Err(e) => tracing::warn!("no Sent folder: {}", e.detail.unwrap_or(e.message)),
            }
        }

        let at = chrono::Utc::now().timestamp_millis();
        let key = invite.response_key();
        let stored = Stored { sequence: invite.sequence, status: r.status, at };
        self.store().update_value(self.owner(), RESPONSES, |map: &mut HashMap<String, Stored>| {
            map.insert(key, stored);
            if map.len() > MAX_RESPONSES {
                let mut by_age: Vec<(String, i64)> = map.iter().map(|(k, v)| (k.clone(), v.at)).collect();
                by_age.sort_by_key(|(_, at)| *at);
                for (k, _) in by_age.into_iter().take(map.len() - MAX_RESPONSES) {
                    map.remove(&k);
                }
            }
            Ok(())
        })?;
        let calendar = self.dav_file_invite(&cal, r.status).await;
        Ok(Responded { response: MyResponse { status: r.status, at: Some(at), current: true }, calendar })
    }
}
