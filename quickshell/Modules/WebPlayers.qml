pragma ComponentBehavior: Bound

import QtQuick
import qs.Common
import qs.Services
import qs.DCommon.Widgets

Column {
    id: root

    required property string query
    required property bool active
    readonly property bool canOpen: UiConfig.onlineSearchOn && SettingsService.searchAllowed
    property var sessions: ({})
    property bool pending: false
    visible: active && !!sessions.available && (root.canOpen || !!sessions.spotify || !!sessions.apple)
    spacing: Theme.spacingS

    Timer {
        interval: 2000
        repeat: true
        triggeredOnStart: true
        running: root.active && DaemonBridge.connected
        onTriggered: {
            if (root.pending)
                return;
            root.pending = true;
            DaemonBridge.call("webPlayer.status", {}, reply => {
                root.pending = false;
                root.sessions = reply.error ? {} : reply;
            });
        }
    }

    Flow {
        visible: root.canOpen
        width: parent.width
        spacing: Theme.spacingS
        Repeater {
            model: ["spotify", "apple"]
            delegate: DButton {
                required property string modelData
                objectName: "webOpen_" + modelData
                variant: "tonal"
                maximumWidth: root.width
                iconName: "open_in_new"
                text: modelData === "spotify" ? I18n.tr("Spotify", "web player") : I18n.tr("Apple Music", "web player")
                onClicked: SearchService.openWebPlayer(modelData, root.query)
            }
        }
    }

    Repeater {
        model: ["spotify", "apple"]
        delegate: Column {
            id: session
            required property string modelData
            readonly property var info: root.sessions[modelData] ?? {}
            width: root.width
            visible: !!root.sessions[modelData]
            spacing: Theme.spacingXS

            function control(action: string): void {
                DaemonBridge.request("webPlayer.control", {
                    "service": modelData,
                    "action": action
                }, I18n.tr("Couldn't control the web player.", "browser playback error"));
            }

            StyledText {
                width: parent.width
                textFormat: Text.PlainText
                elide: Text.ElideRight
                text: [session.modelData === "spotify" ? I18n.tr("Spotify", "web player") : I18n.tr("Apple Music", "web player"), session.info.title, session.info.artist].filter(s => !!s).join(" · ")
            }

            Flow {
                width: parent.width
                spacing: Theme.spacingS
                DButton {
                    visible: !!session.info.previous
                    variant: "outlined"
                    text: I18n.tr("Previous", "Previous")
                    onClicked: session.control("previous")
                }
                DButton {
                    visible: !!session.info.toggle
                    variant: "tonal"
                    text: session.info.playing ? I18n.tr("Pause", "transport button") : I18n.tr("Play", "button that starts playback")
                    reserveText: I18n.tr("Pause", "transport button")
                    onClicked: session.control("playPause")
                }
                DButton {
                    visible: !!session.info.next
                    variant: "outlined"
                    text: I18n.tr("Next", "Next")
                    onClicked: session.control("next")
                }
            }
        }
    }
}
