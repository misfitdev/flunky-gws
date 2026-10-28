# Groups Settings field evidence matrix

This inventory is from the official `groupssettings:v1` discovery revision `20220614` (63 fields). Defaults come from one live disposable `floci-gcp-` group in the test tenant. A live probe label means one bounded case and readback in the configured organization, not exhaustive validation. The support class records what the Settings endpoint did, including accepted writes that Google ignored.

| Field | Discovery class | Support class | Live default | Current live evidence |
|---|---|---|---|---|
| `allowExternalMembers` | Current | Writable | `false` | Valid write/readback |
| `allowGoogleCommunication` | Deprecated | Writable | `false` | Valid write/readback |
| `allowWebPosting` | Current | Writable | `true` | Valid write/readback |
| `archiveOnly` | Current | Conditional writable | `false` | True alone ignored; true with `NONE_CAN_POST` persists; false exits archive mode and restores manager-only posting |
| `customFooterText` | Current | Writable | `not returned` | Valid write/readback |
| `customReplyTo` | Current | Accepted, no GET state | `not returned` | Valid addresses accepted but omitted on GET; malformed and external `.test` address rejected |
| `customRolesEnabledForSettingsToBeMerged` | Identity/output | Output-only | `false` | Write accepted, ignored |
| `defaultMessageDenyNotificationText` | Current | Writable | `not returned` | Valid write/readback |
| `default_sender` | Current | Accepted, ignored | `not returned` | `GROUP` and invalid enum accepted but ignored on GET |
| `description` | Current | Writable | `test description` | Valid write/readback |
| `email` | Identity/output | Output-only | `test group email` | Readback only |
| `enableCollaborativeInbox` | Current | Writable | `false` | Valid write/readback |
| `favoriteRepliesOnTop` | Current | Accepted, ignored | `true` | Write accepted, ignored |
| `includeCustomFooter` | Current | Writable | `false` | Valid write/readback |
| `includeInGlobalAddressList` | Current | Writable | `true` | Valid write/readback |
| `isArchived` | Current | Writable | `false` | Valid write/readback |
| `kind` | Identity/output | Output-only | `groupsSettings#groups` | Readback only |
| `maxMessageBytes` | Deprecated | Accepted, ignored | `26214400` | Write accepted, ignored |
| `membersCanPostAsTheGroup` | Current | Writable | `false` | Valid write/readback |
| `messageDisplayFont` | Deprecated | Deprecated constant | `DEFAULT_FONT` | `DEFAULT_FONT` accepted; invalid alternate rejected (400) |
| `messageModerationLevel` | Current | Writable | `MODERATE_NONE` | Valid write/readback |
| `name` | Current | Writable | `test group name` | Valid write/readback |
| `primaryLanguage` | Current | Writable | `en_US` | Valid write/readback |
| `replyTo` | Current | Writable | `REPLY_TO_IGNORE` | Valid write/readback |
| `sendMessageDenyNotification` | Current | Writable | `false` | Valid write/readback |
| `showInGroupDirectory` | Deprecated | Accepted, ignored | `false` | Write accepted, ignored |
| `spamModerationLevel` | Current | Writable | `MODERATE` | Valid write/readback |
| `whoCanAdd` | Deprecated | Accepted, ignored | `ALL_MANAGERS_CAN_ADD` | Write accepted, ignored |
| `whoCanAddExternalMembers` | Current | PATCH echo only | `not returned` | Both published values echoed by PATCH; GET omitted both; invalid enum rejected (400) |
| `whoCanAddReferences` | Deprecated | Accepted, ignored | `NONE` | Write accepted, ignored |
| `whoCanApproveMembers` | Deprecated | Writable | `ALL_MANAGERS_CAN_APPROVE` | Valid write/readback; changes current permission |
| `whoCanApproveMessages` | Deprecated | Accepted, ignored | `OWNERS_AND_MANAGERS` | Write accepted, ignored |
| `whoCanAssignTopics` | Deprecated | Accepted, ignored | `OWNERS_AND_MANAGERS` | Write accepted, ignored |
| `whoCanAssistContent` | Current | Writable | `OWNERS_AND_MANAGERS` | Valid write/readback |
| `whoCanBanUsers` | Deprecated | Accepted, ignored | `OWNERS_AND_MANAGERS` | Write accepted, ignored |
| `whoCanContactOwner` | Current | Writable | `ANYONE_CAN_CONTACT` | Valid write/readback |
| `whoCanDeleteAnyPost` | Deprecated | Accepted, ignored | `OWNERS_AND_MANAGERS` | Write accepted, ignored |
| `whoCanDeleteTopics` | Deprecated | Deprecated mirror; direct write ignored | `OWNERS_AND_MANAGERS` | Direct `ALL_MEMBERS` write accepted but ignored; mirrors current permission |
| `whoCanDiscoverGroup` | Current | Writable | `ALL_IN_DOMAIN_CAN_DISCOVER` | Valid write/readback |
| `whoCanEnterFreeFormTags` | Deprecated | Deprecated mirror; direct write ignored | `OWNERS_AND_MANAGERS` | Direct `ALL_MEMBERS` write accepted but ignored; mirrors current permission |
| `whoCanHideAbuse` | Deprecated | Deprecated mirror; direct write ignored | `OWNERS_AND_MANAGERS` | Direct `ALL_MEMBERS` write accepted but ignored; mirrors current permission |
| `whoCanInvite` | Deprecated | Accepted, ignored | `ALL_MANAGERS_CAN_INVITE` | Write accepted, ignored |
| `whoCanJoin` | Current | Writable | `CAN_REQUEST_TO_JOIN` | Valid write/readback |
| `whoCanLeaveGroup` | Current | Writable | `ALL_MEMBERS_CAN_LEAVE` | Valid write/readback |
| `whoCanLockTopics` | Deprecated | Deprecated mirror; direct write ignored | `OWNERS_AND_MANAGERS` | Direct `ALL_MEMBERS` write accepted but ignored; mirrors current permission |
| `whoCanMakeTopicsSticky` | Deprecated | Deprecated mirror; direct write ignored | `OWNERS_AND_MANAGERS` | Direct `ALL_MEMBERS` write accepted but ignored; mirrors current permission |
| `whoCanMarkDuplicate` | Deprecated | Accepted, ignored | `OWNERS_AND_MANAGERS` | Write accepted, ignored |
| `whoCanMarkFavoriteReplyOnAnyTopic` | Deprecated | Deprecated mirror; direct write ignored | `OWNERS_AND_MANAGERS` | Direct `ALL_MEMBERS` write accepted but ignored; mirrors current permission |
| `whoCanMarkFavoriteReplyOnOwnTopic` | Deprecated | Deprecated mirror; direct write ignored | `NONE` | Direct `ALL_MEMBERS` write accepted but ignored; mirrors current permission |
| `whoCanMarkNoResponseNeeded` | Deprecated | Deprecated mirror; direct write ignored | `OWNERS_AND_MANAGERS` | Direct `ALL_MEMBERS` write accepted but ignored; mirrors current permission |
| `whoCanModerateContent` | Current | Writable | `OWNERS_AND_MANAGERS` | Valid write/readback |
| `whoCanModerateMembers` | Current | Writable | `OWNERS_AND_MANAGERS` | Valid write/readback |
| `whoCanModifyMembers` | Deprecated | Writable | `OWNERS_AND_MANAGERS` | Valid write/readback |
| `whoCanModifyTagsAndCategories` | Deprecated | Accepted, ignored | `OWNERS_AND_MANAGERS` | Write accepted, ignored |
| `whoCanMoveTopicsIn` | Deprecated | Accepted, ignored | `OWNERS_AND_MANAGERS` | Write accepted, ignored |
| `whoCanMoveTopicsOut` | Deprecated | Deprecated mirror; direct write ignored | `OWNERS_AND_MANAGERS` | Direct `ALL_MEMBERS` write accepted but ignored; mirrors current permission |
| `whoCanPostAnnouncements` | Deprecated | Deprecated mirror; direct write ignored | `OWNERS_AND_MANAGERS` | Direct `ALL_MEMBERS` write accepted but ignored; mirrors current permission |
| `whoCanPostMessage` | Current | Writable | `ANYONE_CAN_POST` | Valid write/readback |
| `whoCanTakeTopics` | Deprecated | Accepted, ignored | `OWNERS_AND_MANAGERS` | Write accepted, ignored |
| `whoCanUnassignTopic` | Deprecated | Deprecated mirror; direct write ignored | `OWNERS_AND_MANAGERS` | Direct `ALL_MEMBERS` write accepted but ignored; mirrors current permission |
| `whoCanUnmarkFavoriteReplyOnAnyTopic` | Deprecated | Deprecated mirror; direct write ignored | `OWNERS_AND_MANAGERS` | Direct `ALL_MEMBERS` write accepted but ignored; mirrors current permission |
| `whoCanViewGroup` | Current | Writable | `ALL_MEMBERS_CAN_VIEW` | Valid write/readback |
| `whoCanViewMembership` | Current | Writable | `ALL_MEMBERS_CAN_VIEW` | Valid write/readback |

The emulator recognizes every discovery field name. These classifications are based on the saved single-organization probes; behavior under other policies and untested value combinations remains unverified. See [support limits](GROUP_SETTINGS_SUPPORT.md) and [observed response cases](GROUP_SETTINGS_VALIDATION.md).
