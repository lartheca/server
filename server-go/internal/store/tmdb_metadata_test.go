package store

import (
    "context"
    "encoding/json"
    "strings"
    "testing"
    "time"
)

func TestTMDBAssociationPreservesCatalogue(t *testing.T) {
    forEachDB(t, func(t *testing.T, s *Store) {
        ctx := context.Background()
        now := time.Now().UTC().Truncate(time.Millisecond)
        exec := func(q string, args ...any) {
            t.Helper()
            if _, err := s.db.ExecContext(ctx,s.q(q),args...); err != nil { t.Fatal(err) }
        }
        authorize := func(email, node, pin string, admin bool) (DeviceSession,string) {
            t.Helper()
            a, profile, err := s.CreateAccount(ctx,email,"Owner","hash","Main",pin,admin)
            if err != nil { t.Fatal(err) }
            d, err := s.RequestDevice(ctx,node,"Mac","macos")
            if err != nil { t.Fatal(err) }
            exec("UPDATE devices SET status=?,approved_at=?,locked_user_id=? WHERE id=?","approved",timeArg(now),a.ID,d.ID)
            session,_,err := s.IssueDeviceSession(ctx,node,a.ID,now,now.Add(time.Hour))
            if err != nil { t.Fatal(err) }
            unlock,_,err := s.IssueProfileUnlock(ctx,session,profile,pin,now)
            if err != nil { t.Fatal(err) }
            return session,unlock
        }
        admin, unlock := authorize("tmdb-admin@example.test",strings.Repeat("a",64),"pin-hash",true)
        user, userUnlock := authorize("tmdb-user@example.test",strings.Repeat("b",64),"",false)
        lib,item := NewID(),NewID()
        exec("INSERT INTO libraries(id,name,universe,is_restricted,media_type,enabled) VALUES (?,?,?,?,?,?)",lib,"Films","video",false,"movies",true)
        for _, u := range []string{admin.UserID,user.UserID} {
            exec("INSERT INTO library_grants(user_id,library_id,can_play) VALUES (?,?,?)",u,lib,true)
        }
        exec("INSERT INTO media_items(id,library_id,kind,title,sort_title) VALUES (?,?,?,?,?)",item,lib,"movie","Local title","Local title")
        // Establish an unrelated metadata key in the two supported dialects.
        if s.dialect == Postgres {
            exec("UPDATE media_items SET metadata=CAST(? AS jsonb),external_ids=CAST(? AS jsonb) WHERE id=?",`{"other":{"keep":true}}`,`{"imdb":"tt123"}`,item)
        } else {
            exec("UPDATE media_items SET metadata=?,external_ids=? WHERE id=?",`{"other":{"keep":true}}`,`{"imdb":"tt123"}`,item)
        }
        snapshot := &TMDBSnapshot{ID:335983,Title:"Venom",Overview:"Provider description",Date:"2018-10-03",Language:"fr",PosterPath:"/example.jpg"}
        if err := s.SetTMDBMetadata(ctx,user,userUnlock,item,"movie",snapshot,now); err == nil { t.Fatal("ordinary account changed metadata") }
        if err := s.SetTMDBMetadata(ctx,admin,userUnlock,item,"movie",snapshot,now); err == nil { t.Fatal("cross-session unlock accepted") }
        if err := s.SetTMDBMetadata(ctx,admin,unlock,item,"series",snapshot,now); err == nil { t.Fatal("wrong media kind accepted") }
        if err := s.SetTMDBMetadata(ctx,admin,unlock,item,"movie",snapshot,now); err != nil { t.Fatal(err) }
        got,err := s.GetCatalogItem(ctx,user,userUnlock,item,now)
        if err != nil || got.Title != "Local title" || got.TMDB == nil || got.TMDB.ID != snapshot.ID || got.TMDB.Title != snapshot.Title {
            t.Fatalf("association lookup: %+v %v",got,err)
        }
        checkKeys := func(linked bool) {
            t.Helper()
            var metadata,ids string
            if err := s.db.QueryRowContext(ctx,s.q("SELECT CAST(metadata AS TEXT),CAST(external_ids AS TEXT) FROM media_items WHERE id=?"),item).Scan(&metadata,&ids);err!=nil { t.Fatal(err) }
            var m,e map[string]any
            if json.Unmarshal([]byte(metadata),&m)!=nil || json.Unmarshal([]byte(ids),&e)!=nil { t.Fatal("invalid JSON") }
            if m["other"]==nil || e["imdb"]!="tt123" { t.Fatal("unrelated metadata overwritten") }
            if linked && e["tmdb"]!="335983" { t.Fatal("missing TMDB ID") }
            if !linked && (e["tmdb"]!=nil || m["tmdb"]!=nil) { t.Fatal("association not removed") }
        }
        checkKeys(true)
        other := *snapshot
        other.ID++
        if err := s.SetAutomaticTMDBMetadata(ctx,admin,unlock,item,"movie",&other,now); err == nil { t.Fatal("automatic association overwrote manual link") }
        checkKeys(true)
        exec("UPDATE libraries SET enabled=? WHERE id=?",false,lib)
        if err := s.SetTMDBMetadata(ctx,admin,unlock,item,"movie",nil,now);err==nil { t.Fatal("disabled library accepted") }
        exec("UPDATE libraries SET enabled=? WHERE id=?",true,lib)
        if err := s.SetTMDBMetadata(ctx,admin,unlock,item,"movie",nil,now.Add(16*time.Minute));err==nil { t.Fatal("expired unlock accepted") }
        if err := s.SetTMDBMetadata(ctx,admin,unlock,item,"movie",nil,now);err!=nil { t.Fatal(err) }
        checkKeys(false)
        if err := s.SetAutomaticTMDBMetadata(ctx,admin,unlock,item,"movie",snapshot,now); err == nil { t.Fatal("automatic association restored explicitly removed link") }
        checkKeys(false)
        got,err=s.GetCatalogItem(ctx,user,userUnlock,item,now)
        if err!=nil || got.TMDB!=nil || got.Title!="Local title" { t.Fatalf("unlink lookup: %+v %v",got,err) }
    })
}
