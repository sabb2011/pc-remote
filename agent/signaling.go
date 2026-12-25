package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log"
	"sync"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
)

type sigMsg struct {
	Type string `json:"t"`
	SID  string `json:"sid"`
	SDP  string `json:"sdp"`
}

// signaler waits for encrypted offers on several public MQTT brokers at once.
// Only the short connection setup goes through them, never the picture or input.
type signaler struct {
	sec     *secrets
	clients []mqtt.Client
	onOffer func(sdp string) (string, error)
	onState func(online bool)

	mu      sync.Mutex
	answers map[string]string // sid -> sealed answer; "" while being prepared
}

func startSignaler(sec *secrets, brokers []string, onOffer func(string) (string, error), onState func(bool)) *signaler {
	s := &signaler{sec: sec, onOffer: onOffer, onState: onState, answers: map[string]string{}}
	for _, url := range brokers {
		id := make([]byte, 8)
		rand.Read(id)
		o := mqtt.NewClientOptions().AddBroker(url).
			SetClientID("pcr" + hex.EncodeToString(id)).
			SetConnectRetry(true).SetConnectRetryInterval(10 * time.Second).
			SetAutoReconnect(true).SetMaxReconnectInterval(30 * time.Second).
			SetKeepAlive(30 * time.Second).SetOrderMatters(false)
		o.SetOnConnectHandler(func(c mqtt.Client) {
			log.Printf("broker connected: %s", url)
			t := c.Subscribe("pcr1/"+sec.room+"/a", 1, s.handle)
			if t.WaitTimeout(10*time.Second) && t.Error() != nil {
				log.Printf("subscribe %s: %v", url, t.Error())
			}
			s.report()
		})
		o.SetConnectionLostHandler(func(_ mqtt.Client, err error) {
			log.Printf("broker lost: %s: %v", url, err)
			s.report()
		})
		s.clients = append(s.clients, mqtt.NewClient(o))
	}
	for _, c := range s.clients {
		c.Connect()
	}
	return s
}

func (s *signaler) report() {
	for _, c := range s.clients {
		if c.IsConnectionOpen() {
			s.onState(true)
			return
		}
	}
	s.onState(false)
}

func (s *signaler) stop() {
	for _, c := range s.clients {
		go c.Disconnect(200)
	}
}

func (s *signaler) handle(_ mqtt.Client, m mqtt.Message) {
	if len(m.Payload()) > 128<<10 {
		return
	}
	plain, err := s.sec.open(string(m.Payload()), "to-agent")
	if err != nil {
		return // someone without the code
	}
	var msg sigMsg
	if json.Unmarshal(plain, &msg) != nil || msg.Type != "offer" || len(msg.SID) != 32 {
		return
	}
	if _, err := hex.DecodeString(msg.SID); err != nil {
		return
	}

	// The same offer arrives through every broker and is repeated by the site
	// until it is answered.
	s.mu.Lock()
	sealed, seen := s.answers[msg.SID]
	if !seen {
		if len(s.answers) > 200 {
			s.answers = map[string]string{}
		}
		s.answers[msg.SID] = ""
	}
	s.mu.Unlock()
	if seen && sealed == "" {
		return
	}
	if !seen {
		answer, err := s.onOffer(msg.SDP)
		if err != nil {
			log.Printf("offer: %v", err)
			return
		}
		b, _ := json.Marshal(sigMsg{"answer", msg.SID, answer})
		sealed = s.sec.seal(b, "to-client:"+msg.SID)
		s.mu.Lock()
		s.answers[msg.SID] = sealed
		s.mu.Unlock()
	}
	for _, c := range s.clients {
		if c.IsConnectionOpen() {
			c.Publish("pcr1/"+s.sec.room+"/c/"+msg.SID, 1, false, sealed)
		}
	}
}
