package main

import (
	"bytes"
	"fmt"
	"image/jpeg"
	"os"
	"sort"
	"time"

	"github.com/disintegration/imaging"
	"github.com/gin-gonic/gin"
	"github.com/joho/godotenv"
	"github.com/nedpals/supabase-go"
	"github.com/robfig/cron/v3"
)

// --- STRUCTURES ---

type Event struct {
	ID           string   `json:"id,omitempty"`
	Title        string   `json:"title"`
	Description  string   `json:"description"`
	Category     string   `json:"category"`
	LocationName string   `json:"location_name"`
	MediaURL     string   `json:"media_url"`
	Tags         []string `json:"tags"` // NOUVEAU : Pour l'algorithme
}

type SwipeRequest struct {
	UserID  string `json:"user_id"`
	EventID string `json:"event_id"`
	Action  string `json:"action"` // "liked" ou "passed"
}

type MatchRequest struct {
	SenderID   string `json:"sender_id"`
	ReceiverID string `json:"receiver_id"`
}

type UserProfile struct {
	ID              string `json:"id"`
	InvitationsLeft int    `json:"invitations_left"`
}

import "strings"

// Nettoie les tags : enlève les espaces, met en minuscule et supprime les doublons
func cleanTags(tags []string) []string {
	uniqueTags := make(map[string]bool)
	var cleaned []string

	for _, t := range tags {
		// Enlève les espaces autour et met en minuscule
		t = strings.ToLower(strings.TrimSpace(t))
		// Enlève le # s'il est présent au début pour uniformiser
		t = strings.TrimPrefix(t, "#")
		
		if t != "" && !uniqueTags[t] {
			uniqueTags[t] = true
			cleaned = append(cleaned, t)
		}
	}
	return cleaned
}

func main() {
	godotenv.Load()

	sb := supabase.CreateClient(os.Getenv("SUPABASE_URL"), os.Getenv("SUPABASE_KEY"))
	r := gin.Default()

	// ==========================================
	// ⏱️ LOGIQUE DES 25 : RESET À MINUIT (PNR)
	// ==========================================
	location, _ := time.LoadLocation("Africa/Brazzaville")
	c := cron.New(cron.WithLocation(location))

	c.AddFunc("0 0 * * *", func() {
		fmt.Println("🕛 Minuit à PNR : Recharge des 25 invitations...")
		var updated []map[string]interface{}
		sb.DB.From("profiles").Update(map[string]interface{}{"invitations_left": 25}).Neq("id", "").Execute(&updated)
	})
	c.Start()

	// ==========================================
	// 📡 ROUTES PROFILES
	// ==========================================

	r.GET("/profiles", func(ctx *gin.Context) {
		var profiles []map[string]interface{}
		err := sb.DB.From("profiles").Select("*").Execute(&profiles)
		if err != nil {
			ctx.JSON(500, gin.H{"error": "Impossible de lire la table profiles", "details": err.Error()})
			return
		}
		ctx.JSON(200, profiles)
	})

	r.PATCH("/profiles/:id", func(ctx *gin.Context) {
		id := ctx.Param("id")
		var updateData map[string]interface{}
		if err := ctx.ShouldBindJSON(&updateData); err != nil {
			ctx.JSON(400, gin.H{"error": "JSON invalide"})
			return
		}

		var result []map[string]interface{}
		err := sb.DB.From("profiles").Update(updateData).Eq("id", id).Execute(&result)

		if err != nil {
			fmt.Println("❌ Erreur Supabase:", err.Error())
			ctx.JSON(500, gin.H{"error": err.Error()})
			return
		}
		ctx.JSON(200, gin.H{"status": "success", "data": result})
	})

	// ==========================================
	// ⚡ ROUTES SOCIALES (SWIPE & MATCH)
	// ==========================================

	r.POST("/swipes", func(ctx *gin.Context) {
		var req SwipeRequest
		if err := ctx.ShouldBindJSON(&req); err != nil {
			ctx.JSON(400, gin.H{"error": "Données invalides"})
			return
		}
		go func() {
			var res []map[string]interface{}
			sb.DB.From("swipes").Insert(req).Execute(&res)
		}()
		ctx.JSON(200, gin.H{"status": "recorded"})
	})

	r.POST("/friend-requests", func(ctx *gin.Context) {
		var req MatchRequest
		if err := ctx.ShouldBindJSON(&req); err != nil {
			ctx.JSON(400, gin.H{"error": "Données invalides"})
			return
		}

		if req.SenderID == req.ReceiverID {
			ctx.JSON(400, gin.H{"error": "Auto-invitation impossible"})
			return
		}

		var profile []UserProfile
		err := sb.DB.From("profiles").Select("invitations_left").Eq("id", req.SenderID).Execute(&profile)

		if err != nil || len(profile) == 0 || profile[0].InvitationsLeft <= 0 {
			ctx.JSON(403, gin.H{"error": "Quota épuisé", "message": "Reviens demain !"})
			return
		}

		var res []map[string]interface{}
		err = sb.DB.From("match_requests").Insert(req).Execute(&res)

		if err == nil {
			newCount := profile[0].InvitationsLeft - 1
			sb.DB.From("profiles").Update(map[string]interface{}{"invitations_left": newCount}).Eq("id", req.SenderID).Execute(&res)

			ctx.JSON(200, gin.H{
				"status":           "success",
				"invitations_left": newCount,
			})
		} else {
			ctx.JSON(409, gin.H{"error": "Déjà envoyé", "message": "Tu as déjà sollicité ce profil."})
		}
	})

	r.DELETE("/friend-requests", func(ctx *gin.Context) {
		var req MatchRequest
		if err := ctx.ShouldBindJSON(&req); err != nil {
			ctx.JSON(400, gin.H{"error": "Données invalides"})
			return
		}

		var existingRequest []map[string]interface{}
		err := sb.DB.From("match_requests").Select("*").Eq("sender_id", req.SenderID).Eq("receiver_id", req.ReceiverID).Execute(&existingRequest)

		if err != nil || len(existingRequest) == 0 {
			ctx.JSON(200, gin.H{"status": "nothing_to_cancel", "message": "Aucune demande trouvée dans la base"})
			return
		}

		var res []map[string]interface{}
		sb.DB.From("match_requests").Delete().Eq("sender_id", req.SenderID).Eq("receiver_id", req.ReceiverID).Execute(&res)

		var profile []UserProfile
		sb.DB.From("profiles").Select("invitations_left").Eq("id", req.SenderID).Execute(&profile)

		if len(profile) > 0 {
			newCount := profile[0].InvitationsLeft + 1
			if newCount > 25 {
				newCount = 25
			}
			sb.DB.From("profiles").Update(map[string]interface{}{"invitations_left": newCount}).Eq("id", req.SenderID).Execute(&res)

			ctx.JSON(200, gin.H{
				"status":           "cancelled",
				"invitations_left": newCount,
				"message":          "Invitation annulée et point récupéré",
			})
			return
		}
		ctx.JSON(200, gin.H{"status": "cancelled"})
	})

	// ==========================================
	// 🧠 MOTEUR DE RECOMMANDATION (ALGORITHME)
	// ==========================================

	r.GET("/for-you/:user_id", func(ctx *gin.Context) {
		userID := ctx.Param("user_id")

		// 1. On récupère les catégories que l'utilisateur aime (via ses swipes 'liked')
		var likedSwipes []map[string]interface{}
		sb.DB.From("swipes").Select("events(category)").Eq("user_id", userID).Eq("action", "liked").Execute(&likedSwipes)

		categoryScores := make(map[string]int)
		for _, s := range likedSwipes {
			if eventData, ok := s["events"].(map[string]interface{}); ok {
				cat := fmt.Sprintf("%v", eventData["category"])
				categoryScores[cat]++
			}
		}

		// 2. On récupère tous les événements
		var events []Event
		sb.DB.From("events").Select("*").Execute(&events)

		// 3. On trie les événements par pertinence (Score de catégorie)
		sort.Slice(events, func(i, j int) bool {
			return categoryScores[events[i].Category] > categoryScores[events[j].Category]
		})

		ctx.JSON(200, gin.H{
			"recommendations":  events,
			"user_preferences": categoryScores,
		})
	})

	// ==========================================
	// 🎬 ROUTES CONTENU (EVENTS & UPLOAD)
	// ==========================================

	r.GET("/events", func(c *gin.Context) {
		category := c.Query("category")
		var events []map[string]interface{}
		builder := sb.DB.From("events").Select("*")
		if category != "" {
			builder.Eq("category", category).Execute(&events)
		} else {
			builder.Execute(&events)
		}
		c.JSON(200, events)
	})

	r.POST("/upload", func(c *gin.Context) {
		file, _ := c.FormFile("image")
		src, _ := file.Open()
		defer src.Close()
		img, _ := imaging.Decode(src)
		dstImg := imaging.Resize(img, 1080, 0, imaging.Lanczos)
		buf := new(bytes.Buffer)
		jpeg.Encode(buf, dstImg, &jpeg.Options{Quality: 85})

		fileName := fmt.Sprintf("%d.jpg", time.Now().Unix())
		filePath := "posters/" + fileName
		sb.Storage.From("event-images").Upload(filePath, buf, nil)

		// Nettoyage de l'URL pour PNR : Utilisation de l'URL publique
		publicURL := fmt.Sprintf("%s/storage/v1/object/public/event-images/%s", os.Getenv("SUPABASE_URL"), filePath)
		c.JSON(200, gin.H{"url": publicURL})
	})

	r.POST("/events", func(c *gin.Context) {
		var newEvent Event
		if err := c.ShouldBindJSON(&newEvent); err != nil {
			c.JSON(400, gin.H{"error": "JSON invalide"})
			return
		}
	
		// --- NETTOYAGE DES TAGS ICI ---
		newEvent.Tags = cleanTags(newEvent.Tags)
		// ------------------------------
	
		var inserted []map[string]interface{}
		err := sb.DB.From("events").Insert(newEvent).Execute(&inserted)
		
		if err != nil {
			c.JSON(500, gin.H{"error": "Erreur lors de l'insertion"})
			return
		}
		c.JSON(201, inserted)
	})

	r.POST("/accept-request", func(ctx *gin.Context) {
		var req MatchRequest
		if err := ctx.ShouldBindJSON(&req); err != nil {
			ctx.JSON(400, gin.H{"error": "Données invalides"})
			return
		}

		var res []map[string]interface{}
		err := sb.DB.From("match_requests").Update(map[string]interface{}{"status": "accepted"}).Eq("sender_id", req.SenderID).Eq("receiver_id", req.ReceiverID).Execute(&res)

		if err != nil || len(res) == 0 {
			ctx.JSON(500, gin.H{"error": "Impossible d'accepter le match"})
			return
		}

		ctx.JSON(200, gin.H{"status": "matched", "message": "Vous êtes maintenant connectés !"})
	})

	r.Run(":8080")
}
