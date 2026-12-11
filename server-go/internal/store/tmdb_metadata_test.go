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
        // Reproduce a file already indexed before automatic association was added.
        exec("UPDATE media_items SET title=?,sort_title=?,year=? WHERE id=?","Avengers - Endgame","Avengers - Endgame",2019,item)
        candidates,err := s.ListAutomaticTMDBCandidates(ctx,admin,unlock,lib,now)
        if err != nil || len(candidates)!=1 || candidates[0].ID!=item || candidates[0].Year==nil || *candidates[0].Year!=2019 {
            t.Fatalf("unassociated existing movie must be selected: %+v %v",candidates,err)
        }
        denied,err := s.ListAutomaticTMDBCandidates(ctx,user,userUnlock,lib,now)
        if err==nil && len(denied)!=0 { t.Fatal("ordinary account received automatic candidates") }
        auto := &TMDBSnapshot{ID:299534,Title:"Avengers : Endgame",Date:"2019-04-24",Language:"fr"}
        if err:=s.SetAutomaticTMDBMetadata(ctx,admin,unlock,item,"movie",auto,now);err!=nil { t.Fatal(err) }
        linked,err:=s.GetCatalogItem(ctx,user,userUnlock,item,now)
        if err!=nil || linked.TMDB==nil || linked.TMDB.ID!=auto.ID { t.Fatalf("automatic association not visible: %+v %v",linked,err) }
        candidates,err=s.ListAutomaticTMDBCandidates(ctx,admin,unlock,lib,now)
        if err!=nil || len(candidates)!=0 { t.Fatalf("associated item selected again: %+v %v",candidates,err) }
        // Restore the local scanner title to exercise a manual override.
        exec("UPDATE media_items SET title=?,sort_title=? WHERE id=?","Local title","Local title",item)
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
