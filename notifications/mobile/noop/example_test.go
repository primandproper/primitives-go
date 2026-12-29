package noop_test

import (
	"context"
	"fmt"

	"github.com/primandproper/primitives-go/v3/notifications/mobile"
	"github.com/primandproper/primitives-go/v3/notifications/mobile/noop"
)

func Example_pushNotificationSender() {
	sender := noop.NewPushNotificationSender()

	err := sender.SendPush(context.Background(), mobile.PlatformIOS, "device-token-abc", &mobile.Message{
		Title: "New Message",
		Body:  "You have a new message!",
	})

	fmt.Println(err)
	// Output: <nil>
}
