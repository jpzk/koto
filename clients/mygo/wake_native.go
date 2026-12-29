//go:build !js

package main

import (
	"sync"

	"github.com/egoist/mygo"
)

// newWake tells that the app is in front again, or the computer awake: a phone
// lets connections die meanwhile. All logins of a run share the one channel;
// they follow each other.
var newWake = sync.OnceValue(func() <-chan struct{} {
	wake := make(chan struct{}, 1)
	poke := func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	mygo.Power.OnResume(poke)
	mygo.App.OnDidBecomeActive(poke) // OnActivate is only for the Dock
	return wake
})
